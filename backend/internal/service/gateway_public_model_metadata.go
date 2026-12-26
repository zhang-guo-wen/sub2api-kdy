package service

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
)

// ModelsListGroup is the result of the handler's existing authorization and
// allowlist checks. ModelIDs is nil for a pinned list filtered upstream.
type ModelsListGroup struct {
	Group    *Group
	Platform string
	ModelIDs []string
}

type modelsListGroupsKey struct{}

func WithModelsListGroups(ctx context.Context, groups []ModelsListGroup) context.Context {
	return context.WithValue(ctx, modelsListGroupsKey{}, groups)
}

// Request-local only: never put user-specific tier decisions in the public
// model cache. Decode each account's upstream snapshot once, not once per ID.
type publicModelProjection struct {
	ctx      context.Context
	svc      *GatewayService
	groups   []publicModelGroup
	defaults map[string]publicModelFacts
	fast     *OpenAIFastPolicySettings
	beta     *BetaPolicySettings
}

type publicModelGroup struct {
	group     *Group
	platform  string
	visible   map[string]bool
	routes    []CompositeModelRoute
	accounts  []Account
	snapshots []map[string]UpstreamModelMetadata
}

type publicModelFacts struct {
	protocol                 string
	contextWindow, maxOutput int64
	inputs, levels, tiers    []string
	defaultLevel             string
}

type publicServiceTier struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (s *GatewayService) publicModelProjection(ctx context.Context, platform string) *publicModelProjection {
	if ctx == nil {
		return nil
	}
	groups, ok := ctx.Value(modelsListGroupsKey{}).([]ModelsListGroup)
	if !ok {
		group, _ := ctx.Value(ctxkey.Group).(*Group)
		groups = []ModelsListGroup{{Group: group, Platform: platform}}
	}
	p := &publicModelProjection{svc: s, ctx: ctx, defaults: make(map[string]publicModelFacts), fast: DefaultOpenAIFastPolicySettings(), beta: DefaultBetaPolicySettings()}
	for _, listing := range groups {
		group := listing.Group
		if group == nil || group.ID <= 0 || (listing.ModelIDs != nil && len(listing.ModelIDs) == 0) {
			continue
		}
		g := publicModelGroup{group: group, platform: firstNonEmpty(listing.Platform, group.Platform)}
		if listing.ModelIDs != nil {
			g.visible = make(map[string]bool, len(listing.ModelIDs))
			for _, id := range listing.ModelIDs {
				g.visible[strings.TrimSpace(id)] = true
			}
		}
		if g.platform == PlatformComposite && s.compositeResolver != nil {
			routes, err := s.compositeResolver.routesForGroup(ctx, group.ID)
			if err != nil {
				// Do not widen a multi-group result when one group's routing
				// projection is unavailable. The regular public catalogue remains.
				return nil
			}
			g.routes = routes
		}
		if s.schedulerSnapshot != nil {
			// The handler has just warmed this group's platform catalogue. Only
			// read configured pools for represented platforms; transiently cooling
			// accounts must still constrain the advertised capabilities.
			platforms := map[string]struct{}{g.platform: {}}
			if g.platform == PlatformComposite {
				platforms = make(map[string]struct{})
				for provider := range s.GetSchedulablePlatforms(ctx, &group.ID) {
					platforms[provider] = struct{}{}
				}
				for _, r := range g.routes {
					platforms[r.TargetPlatform] = struct{}{}
				}
			}
			for provider := range platforms {
				accounts, _, _ := s.schedulerSnapshot.listConfiguredPoolAccountsSnapshotReadOnly(ctx, &group.ID, provider, false)
				for _, a := range accounts {
					if a.Platform == provider {
						g.accounts = append(g.accounts, a)
					}
				}
			}
		} else if s.accountRepo != nil && !schedulerSnapshotOnlyFromContext(ctx) {
			// One group lookup for legacy services without a scheduler. The
			// diagnosis projection omits plan_type, base_url and model snapshots.
			if pool, ok := s.accountRepo.(schedulerSnapshotPoolLister); ok {
				g.accounts, _ = pool.ListSchedulerSnapshotPoolAccounts(ctx, &group.ID, groupCatalogPlatforms(), false)
			} else {
				g.accounts, _ = s.accountRepo.ListModelAvailabilityCandidates(ctx, &group.ID, groupCatalogPlatforms(), false)
			}
		}
		g.snapshots = make([]map[string]UpstreamModelMetadata, len(g.accounts))
		for i := range g.accounts {
			if snapshot := g.accounts[i].GetUpstreamModelMetadataSnapshot(); snapshot != nil {
				g.snapshots[i] = snapshot.Models
			}
		}
		p.groups = append(p.groups, g)
	}
	if len(p.groups) == 0 {
		return nil
	}
	if s.settingService != nil {
		p.fast, _ = s.settingService.GetOpenAIFastPolicySettings(ctx)
		p.beta, _ = s.settingService.GetBetaPolicySettings(ctx)
	}
	return p
}

// A paid tier must be usable via the advertised native endpoint. A
// Responses-only route is not evidence of Chat Completions or Messages support.
func (g *publicModelGroup) target(id string) (platform, target, protocol string, alias bool) {
	platform, target = g.platform, id
	if platform == PlatformComposite {
		chat, hasChat := matchCompositeRoute(g.routes, id, CompositeRouteEndpointChatCompletions)
		messages, hasMessages := matchCompositeRoute(g.routes, id, CompositeRouteEndpointMessages)
		switch {
		case hasChat && IsOpenAIResponsesCompatibleGatewayPlatform(chat.TargetPlatform):
			return chat.TargetPlatform, firstNonEmpty(chat.UpstreamModel, id), "gpt", true
		case hasMessages && messages.TargetPlatform == PlatformAnthropic:
			return messages.TargetPlatform, firstNonEmpty(messages.UpstreamModel, id), "claude", true
		case hasChat:
			return chat.TargetPlatform, firstNonEmpty(chat.UpstreamModel, id), "gpt", true
		case hasMessages:
			return messages.TargetPlatform, firstNonEmpty(messages.UpstreamModel, id), "claude", true
		case codexCompositeRouteMatchesModel(g.routes, id):
			return "", "", "", true
		default:
			platform, target, _ = resolveCodexCompositeModelTarget(id, g.accounts, nil, true)
		}
	}
	switch {
	case platform == PlatformAnthropic:
		protocol = "claude"
	case IsOpenAIResponsesCompatibleGatewayPlatform(platform):
		protocol = "gpt"
	}
	return
}

// Project just capability facts. Never copy display names, descriptions,
// vendor prices or arbitrary properties from a private target to its alias.
func (p *publicModelProjection) modelDefaults(id, platform string) publicModelFacts {
	if fallback, ok := p.defaults[id]; ok {
		return fallback
	}
	m := p.svc.ModelMetadataCatalog().Resolve(p.ctx, id, platform, nil)
	f := publicModelFacts{inputs: m.InputModalities, levels: m.SupportedReasoningLevels, defaultLevel: m.DefaultReasoningLevel, contextWindow: m.ContextWindow, maxOutput: m.MaxOutputTokens}
	if p.svc.billingService != nil && p.svc.billingService.pricingService != nil && (f.contextWindow <= 0 || f.maxOutput <= 0) {
		if card := p.svc.billingService.pricingService.GetIdentifiedModelPricing(id); card != nil {
			if f.contextWindow <= 0 {
				f.contextWindow = int64(card.MaxInputTokens)
			}
			if f.maxOutput <= 0 {
				f.maxOutput = int64(card.MaxOutputTokens)
			}
		}
	}
	if isOpenAICodexGPTModel(id) || isClaudeCodexModel(id) || isGrokCodexModel(id) || isKimiK31Model(id) {
		d := newConfiguredCodexModelDescriptor(id)
		if f.contextWindow <= 0 && (len(d.officialMetadata) > 0 || isOpenAIGPT6AstraModel(id) || isGrokCodexModel(id)) {
			f.contextWindow = d.ContextWindow
		}
		if len(f.inputs) == 0 {
			if len(d.officialMetadata) > 0 {
				f.inputs = d.InputModalities
			} else if isOpenAICodexImageInputModel(id) || isAnthropicClaudeImageInputModel(id) {
				f.inputs = []string{"text", "image"}
			}
		}
		if len(f.levels) == 0 && !(len(d.SupportedReasoningLevels) == 1 && d.SupportedReasoningLevels[0].Effort == "none") {
			for _, level := range d.SupportedReasoningLevels {
				f.levels = append(f.levels, level.Effort)
			}
		}
		if f.defaultLevel == "" && d.DefaultReasoningLevel != nil {
			f.defaultLevel = *d.DefaultReasoningLevel
		}
	}
	p.defaults[id] = f
	return f
}

// Whitelist tier IDs only, never publish provider-supplied labels or prices.
func publicTierIDs(raw json.RawMessage, protocol string) []string {
	var tiers []publicServiceTier
	if json.Unmarshal(raw, &tiers) != nil {
		return nil
	}
	var ids []string
	for _, tier := range tiers {
		if protocol == "claude" {
			if strings.EqualFold(strings.TrimSpace(tier.ID), "fast") {
				return []string{"fast"}
			}
			continue
		}
		id := normalizedOpenAIServiceTierValue(tier.ID)
		if (id == OpenAIFastTierPriority || id == OpenAIFastTierUltrafast) && !stringSliceContains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

func (p *publicModelProjection) accountTiers(g *publicModelGroup, a *Account, protocol, target, model string, metadata UpstreamModelMetadata) []string {
	if protocol == "claude" && a.Platform == PlatformAnthropic {
		// OAuth mimic drops incoming beta headers. Bedrock/Vertex are not
		// native API-key Messages routes. Check policy against the pre-mapping
		// model, just like GatewayService.Forward.
		if a.Type != AccountTypeAPIKey || !isClaudeCodexModel(model) || anthropicSpeedServiceTier(a, "fast", model) == nil || p.beta == nil {
			return nil
		}
		for _, rule := range p.beta.Rules {
			if rule.BetaToken != claude.BetaFastMode || !betaPolicyScopeMatches(rule.Scope, a.IsOAuth(), a.IsBedrock()) {
				continue
			}
			action, _ := resolveRuleAction(rule, target)
			if action != BetaPolicyActionPass {
				return nil
			}
		}
		return []string{"fast"}
	}
	if protocol != "gpt" || a.Platform != PlatformOpenAI || !isOpenAICodexGPTModel(model) || p.fast == nil {
		return nil
	}
	var priority, ultrafast bool
	if raw, declared := metadata.CodexToolCapabilities["service_tiers"]; declared {
		ids := publicTierIDs(raw, protocol)
		priority = stringSliceContains(ids, OpenAIFastTierPriority)
		ultrafast = stringSliceContains(ids, OpenAIFastTierUltrafast)
	} else {
		priority = configuredCodexSupportsPriorityServiceTier(model)
		ultrafast = configuredCodexSupportsUltrafastServiceTier(model) || accountCodexAdvertisesUltrafast(a, model, a.GetOpenAIBaseURL())
	}
	allowed := func(id string) bool {
		action, _ := evaluateOpenAIFastPolicyWithSettings(p.fast, openAIFastPolicyUserID(p.ctx), a, model, id)
		return action == BetaPolicyActionPass || (action == OpenAIFastPolicyActionForcePriority && id == OpenAIFastTierPriority)
	}
	var ids []string
	if priority && allowed(OpenAIFastTierPriority) {
		ids = append(ids, OpenAIFastTierPriority)
	}
	if ultrafast && !g.group.ForceOpenAIFast && allowed(OpenAIFastTierUltrafast) {
		ids = append(ids, OpenAIFastTierUltrafast)
	}
	return ids
}

func publicNonChatModel(id string) bool {
	id = strings.ToLower(codexProviderQualifiedModelID(id))
	return isCodexDedicatedMediaModel(id) || strings.HasPrefix(id, "text-embedding-") ||
		strings.HasPrefix(id, "text-moderation-") || strings.HasPrefix(id, "omni-moderation-") ||
		strings.HasPrefix(id, "whisper-") || strings.HasPrefix(id, "tts-")
}

func (p *publicModelProjection) accountFacts(g *publicModelGroup, index int, target, model, protocol string) publicModelFacts {
	meta := g.snapshots[index][model]
	f := p.modelDefaults(model, g.accounts[index].Platform)
	f.protocol = protocol
	if meta.ContextWindow > 0 {
		f.contextWindow = meta.ContextWindow
	} else if meta.MaxContextWindow > 0 {
		f.contextWindow = meta.MaxContextWindow
	}
	if meta.MaxOutputTokens > 0 {
		f.maxOutput = meta.MaxOutputTokens
	}
	if len(meta.InputModalities) > 0 {
		f.inputs = normalizeCodexInputModalities(meta.InputModalities)
	}
	if meta.Reasoning != nil && !*meta.Reasoning {
		f.levels = []string{} // nil means unknown, [] means explicitly unavailable
	} else if meta.SupportedReasoningLevels != nil {
		f.levels = normalizeReasoningLevels(meta.SupportedReasoningLevels)
	}
	if level := normalizeReasoningLevel(meta.DefaultReasoningLevel); level != "" {
		f.defaultLevel = level
	}
	f.tiers = p.accountTiers(g, &g.accounts[index], protocol, target, model, meta)
	return f
}

func (p *publicModelProjection) apply(entry map[string]json.RawMessage, m *ModelMetadata) {
	var common publicModelFacts
	var count int
	include := func(f publicModelFacts) {
		if count == 0 {
			common = f
		} else {
			common.intersect(f)
		}
		count++
	}
	for i := range p.groups {
		g := &p.groups[i]
		if g.visible != nil && !g.visible[m.ID] {
			continue
		}
		platform, target, protocol, alias := g.target(m.ID)
		if alias {
			setJSONField(entry, "is_alias", true)
		}
		if protocol == "" || target == "" || publicNonChatModel(target) {
			include(publicModelFacts{})
			continue
		}
		// model_routing only orders preferred accounts; the scheduler can
		// fall back to any otherwise eligible member of the pool.
		before := count
		for j := range g.accounts {
			a := &g.accounts[j]
			if a.Platform != platform || !a.IsModelSupported(target) {
				continue
			}
			if protocol == "gpt" && a.IsOpenAICompatible() && !a.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityChatCompletions) {
				continue
			}
			model := strings.TrimSpace(a.mappedModelForRequest(target))
			if model == "" || publicNonChatModel(model) {
				include(publicModelFacts{})
				continue
			}
			include(p.accountFacts(g, j, target, model, protocol))
		}
		if before == count {
			// A cold account projection may still use public limits/effort
			// defaults, but cannot prove an account's paid tier entitlement.
			f := p.modelDefaults(target, platform)
			f.protocol = protocol
			include(f)
		}
	}
	if count == 0 {
		return
	}
	if common.protocol != "" {
		setJSONField(entry, "protocol", common.protocol)
	} else {
		// A protocol conflict rules out endpoint-specific tiers, not the
		// transport-independent limits and input/effort intersection.
		delete(entry, "protocol")
		common.tiers = nil
	}
	// A live pinned catalogue can be more restrictive than an older account
	// snapshot. Neither source may widen the other's positive limits.
	if common.contextWindow > 0 && jsonInt64Field(entry["context_window"]) > common.contextWindow {
		setJSONField(entry, "context_window", common.contextWindow)
	}
	if common.maxOutput > 0 && jsonInt64Field(entry["max_output_tokens"]) > common.maxOutput {
		setJSONField(entry, "max_output_tokens", common.maxOutput)
	}
	if raw, ok := entry["service_tiers"]; ok {
		common.tiers = intersectOrderedStrings(common.tiers, publicTierIDs(raw, common.protocol))
	}
	if raw, ok := entry["supported_reasoning_levels"]; ok {
		var rawLevels []json.RawMessage
		if json.Unmarshal(raw, &rawLevels) == nil {
			common.levels = intersectDeclaredValues(common.levels, reasoningLevelsFromRawEntries(rawLevels))
		}
	}
	if level := normalizeReasoningLevel(jsonStringField(entry["default_reasoning_level"])); level != "" {
		common.defaultLevel = level
	}
	if raw := jsonStringSliceField(entry["input_modalities"]); len(raw) > 0 {
		common.inputs = intersectDeclaredValues(common.inputs, normalizeModelModalities(raw))
	}
	if common.inputs != nil && len(common.inputs) == 0 {
		common.inputs = []string{"text"}
	}
	if len(common.inputs) > 0 {
		setJSONField(entry, "input_modalities", common.inputs)
	}
	if common.contextWindow > 0 {
		m.ContextWindow = common.contextWindow
	}
	if common.maxOutput > 0 {
		m.MaxOutputTokens = common.maxOutput
	}
	if common.inputs != nil {
		m.InputModalities = common.inputs
	}
	var caps map[string]json.RawMessage
	if json.Unmarshal(entry["capabilities"], &caps) == nil && string(caps["reasoning"]) == "false" {
		common.levels = []string{}
	}
	if len(common.levels) > 0 {
		if !stringSliceContains(common.levels, common.defaultLevel) {
			common.defaultLevel = common.levels[0]
		}
		setJSONField(entry, "supported_reasoning_levels", common.levels)
		setJSONField(entry, "default_reasoning_level", common.defaultLevel)
	} else if common.levels != nil {
		setJSONField(entry, "supported_reasoning_levels", []string{})
		delete(entry, "default_reasoning_level")
		if caps == nil && m.Capabilities != nil {
			m.Capabilities.Reasoning = false
		} else {
			if caps == nil {
				caps = make(map[string]json.RawMessage)
			}
			setJSONField(caps, "reasoning", false)
			setJSONField(entry, "capabilities", caps)
		}
	}
	var tiers []publicServiceTier
	for _, id := range common.tiers {
		name := "Fast"
		if id == OpenAIFastTierUltrafast {
			name = "Ultrafast"
		}
		tiers = append(tiers, publicServiceTier{ID: id, Name: name})
	}
	if len(tiers) > 0 {
		setJSONField(entry, "service_tiers", tiers)
	} else {
		delete(entry, "service_tiers")
	}
}

func intersectDeclaredValues(a, b []string) []string {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	return intersectOrderedStrings(a, b)
}

func (f *publicModelFacts) intersect(other publicModelFacts) {
	if f.protocol != other.protocol {
		f.protocol = ""
	}
	if other.contextWindow > 0 && (f.contextWindow <= 0 || other.contextWindow < f.contextWindow) {
		f.contextWindow = other.contextWindow
	}
	if other.maxOutput > 0 && (f.maxOutput <= 0 || other.maxOutput < f.maxOutput) {
		f.maxOutput = other.maxOutput
	}
	f.inputs = intersectDeclaredValues(f.inputs, other.inputs)
	f.levels = intersectDeclaredValues(f.levels, other.levels)
	f.tiers = intersectOrderedStrings(f.tiers, other.tiers)
	if f.defaultLevel != other.defaultLevel {
		f.defaultLevel = ""
	}
}
