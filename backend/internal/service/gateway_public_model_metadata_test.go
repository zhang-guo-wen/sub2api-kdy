package service

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func testPublicCatalogGateway(accounts []Account, routes ...CompositeModelRoute) *GatewayService {
	s := &GatewayService{
		accountRepo:       codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{9: accounts}},
		compositeResolver: NewCompositeRouteResolver(&compositeRouteCountingRepo{routes: routes}),
	}
	s.modelMetadata.once.Do(func() { s.modelMetadata.catalog = newTestModelMetadataCatalog(testModelsDevRegistry()) })
	return s
}

func TestPublicModelMetadataCompositeAliasKeepsPrivateTargetsAndBilledPriceSeparate(t *testing.T) {
	account := func(id int64, metadata UpstreamModelMetadata) Account {
		a := Account{ID: id, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Credentials: map[string]any{"model_mapping": map[string]any{"pool-x": "gpt-6.2-astra"}, "base_url": "https://private-upstream.example"}}
		metadata.DisplayName = "private-upstream"
		a.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{Models: map[string]UpstreamModelMetadata{"gpt-6.2-astra": metadata}})
		return a
	}
	a := account(11, UpstreamModelMetadata{ContextWindow: 300000, MaxOutputTokens: 64000, InputModalities: []string{"text", "image"},
		SupportedReasoningLevels: []string{"low", "high", "max"}, DefaultReasoningLevel: "max",
		CodexToolCapabilities: map[string]json.RawMessage{"service_tiers": json.RawMessage(`[{"id":"priority","name":"private-upstream"},{"id":"ultrafast"}]`)}})
	b := account(12, UpstreamModelMetadata{ContextWindow: 250000, MaxOutputTokens: 128000, InputModalities: []string{"text"},
		SupportedReasoningLevels: []string{"high", "medium"}, DefaultReasoningLevel: "medium",
		CodexToolCapabilities: map[string]json.RawMessage{"service_tiers": json.RawMessage(`[{"id":"priority"},{"id":"provider-private"}]`)}})
	ignored := Account{ID: 13, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"model_mapping": map[string]any{"max": "gpt-4o"}}}
	s := testPublicCatalogGateway([]Account{a, b, ignored}, CompositeModelRoute{GroupID: 9, PublicModel: "max", TargetPlatform: PlatformOpenAI, UpstreamModel: "pool-x", Endpoint: CompositeRouteEndpointChatCompletions, Enabled: true})
	ctx := context.WithValue(context.Background(), ctxkey.Group, &Group{ID: 9, Platform: PlatformComposite})
	prices := []ChannelModelPricing{{Platform: PlatformComposite, Models: []string{"max"}, BillingMode: BillingModeToken, InputPrice: testFloatPointer(0.000002)}}
	got, err := s.EnrichModelsListBody(ctx, []byte(`{"data":[{"id":"max","display_name":"Best"}]}`), PlatformComposite, testPricingResolver(prices, PlatformComposite))
	require.NoError(t, err)
	m := gjson.GetBytes(got, "data.0")
	require.Equal(t, "max", m.Get("id").Str)
	require.Equal(t, "Best", m.Get("display_name").Str)
	require.True(t, m.Get("is_alias").Bool())
	require.Equal(t, "gpt", m.Get("protocol").Str)
	require.EqualValues(t, 250000, m.Get("context_window").Int())
	require.EqualValues(t, 64000, m.Get("max_output_tokens").Int())
	require.JSONEq(t, `["text"]`, m.Get("input_modalities").Raw)
	require.JSONEq(t, `["high"]`, m.Get("supported_reasoning_levels").Raw)
	require.Equal(t, "high", m.Get("default_reasoning_level").Str)
	require.JSONEq(t, `[{"id":"priority","name":"Fast"}]`, m.Get("service_tiers").Raw)
	require.Equal(t, 2.0, m.Get("pricing.input").Float())
	for _, private := range []string{"private", "gpt-6.2-astra", "pool-x", "account_id", "model_mapping"} {
		require.NotContains(t, string(got), private)
	}
}

func TestPublicModelMetadataPassthroughMappingOnlyFilters(t *testing.T) {
	a := Account{ID: 17, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"model_mapping": map[string]any{"gpt-6.3-astra": "gpt-6.2-sol"}},
		Extra:       map[string]any{"openai_passthrough": true, "openai_passthrough_model_filter": true}}
	a.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{Models: map[string]UpstreamModelMetadata{
		"gpt-6.3-astra": {ContextWindow: 80000, CodexToolCapabilities: map[string]json.RawMessage{"service_tiers": json.RawMessage(`[]`)}},
		"gpt-6.2-sol":   {ContextWindow: 180000, CodexToolCapabilities: map[string]json.RawMessage{"service_tiers": json.RawMessage(`[{"id":"priority"}]`)}},
	}})
	s := testPublicCatalogGateway([]Account{a}, CompositeModelRoute{GroupID: 9, PublicModel: "max", TargetPlatform: PlatformOpenAI, UpstreamModel: "gpt-6.3-astra", Enabled: true})
	ctx := context.WithValue(context.Background(), ctxkey.Group, &Group{ID: 9, Platform: PlatformComposite})
	got, err := s.EnrichModelsListBody(ctx, []byte(`{"data":[{"id":"max"}]}`), PlatformComposite, nil)
	require.NoError(t, err)
	require.EqualValues(t, 80000, gjson.GetBytes(got, "data.0.context_window").Int())
	require.Empty(t, gjson.GetBytes(got, "data.0.service_tiers").Array())
}

func TestPublicModelMetadataColdAndCoolingAccountsNeverWidenTiers(t *testing.T) {
	ctx := WithSchedulerSnapshotOnly(context.WithValue(context.Background(), ctxkey.Group, &Group{ID: 9, Platform: PlatformOpenAI}))
	active := &Account{ID: 33, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true}
	until := time.Now().Add(time.Minute)
	cooling := &Account{ID: 34, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, RateLimitResetAt: &until}
	cooling.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{Models: map[string]UpstreamModelMetadata{
		"gpt-6.3-astra": {ContextWindow: 90000, Reasoning: testBoolPointer(false), CodexToolCapabilities: map[string]json.RawMessage{"service_tiers": json.RawMessage(`[]`)}},
	}})
	for _, accounts := range [][]*Account{nil, {active, cooling}} {
		cache := &openAISnapshotCacheStub{snapshotAccounts: accounts}
		s := testPublicCatalogGateway(nil)
		s.schedulerSnapshot = NewSchedulerSnapshotService(cache, nil, nil, nil, &config.Config{RunMode: config.RunModeStandard})
		got, err := s.EnrichModelsListBody(ctx, []byte(`{"data":[{"id":"gpt-6.3-astra"}]}`), PlatformOpenAI, nil)
		require.NoError(t, err)
		m := gjson.GetBytes(got, "data.0")
		require.Empty(t, m.Get("service_tiers").Array())
		require.False(t, m.Get("is_alias").Bool())
		if accounts != nil {
			require.EqualValues(t, 90000, m.Get("context_window").Int())
			require.Empty(t, m.Get("supported_reasoning_levels").Array())
			require.Empty(t, m.Get("default_reasoning_level").Str)
		}
	}
}

func TestPublicModelMetadataAliasUsesCatalogAndRespectsUserPolicy(t *testing.T) {
	s := testPublicCatalogGateway([]Account{{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}},
		CompositeModelRoute{GroupID: 9, PublicModel: "free", TargetPlatform: PlatformOpenAI, UpstreamModel: "deepseek-flash", Enabled: true},
		CompositeModelRoute{GroupID: 9, PublicModel: "fast", TargetPlatform: PlatformOpenAI, UpstreamModel: "gpt-6.2-sol", Enabled: true})
	s.settingService = newOpenAIGatewayServiceWithSettings(t, &OpenAIFastPolicySettings{Rules: []OpenAIFastPolicyRule{
		{ServiceTier: "priority", Scope: "all", UserIDs: []int64{19}, Action: "block"},
		{ServiceTier: "ultrafast", Scope: "all", Action: "filter"},
	}}).settingService
	for _, uid := range []int64{19, 20} {
		ctx := context.WithValue(context.Background(), ctxkey.Group, &Group{ID: 9, Platform: PlatformComposite})
		ctx = context.WithValue(ctx, ctxkey.UserID, uid)
		got, err := s.EnrichModelsListBody(ctx, []byte(`{"data":[{"id":"free"},{"id":"fast"}]}`), PlatformComposite, nil)
		require.NoError(t, err)
		require.NotContains(t, string(got), "deepseek")
		require.EqualValues(t, 1048576, gjson.GetBytes(got, "data.0.context_window").Int())
		require.EqualValues(t, 393216, gjson.GetBytes(got, "data.0.max_output_tokens").Int())
		require.JSONEq(t, `["text","image"]`, gjson.GetBytes(got, "data.0.input_modalities").Raw)
		require.JSONEq(t, `["none","low","high","max"]`, gjson.GetBytes(got, "data.0.supported_reasoning_levels").Raw)
		require.Empty(t, gjson.GetBytes(got, "data.0.service_tiers").Array())
		tiers := gjson.GetBytes(got, "data.1.service_tiers")
		if uid == 19 {
			require.Empty(t, tiers.Array())
		} else {
			require.JSONEq(t, `[{"id":"priority","name":"Fast"}]`, tiers.Raw)
		}
	}
}

func TestPublicModelMetadataHonorsProviderAndFastPolicy(t *testing.T) {
	for _, tc := range []struct{ model, platform, accountType, protocol, beta, expected string }{
		{"gpt-6.3-astra", PlatformOpenAI, AccountTypeAPIKey, "gpt", "", `[{"id":"priority","name":"Fast"}]`},
		{"gpt-6.2-sol", PlatformOpenAI, AccountTypeAPIKey, "gpt", "", `[{"id":"priority","name":"Fast"},{"id":"ultrafast","name":"Ultrafast"}]`},
		{"claude-opus-5", PlatformAnthropic, AccountTypeAPIKey, "claude", "", ""},
		{"claude-opus-5", PlatformAnthropic, AccountTypeAPIKey, "claude", `{"rules":[]}`, `[{"id":"fast","name":"Fast"}]`},
		{"claude-opus-4-8", PlatformAnthropic, AccountTypeBedrock, "claude", `{"rules":[]}`, ""},
		{"claude-opus-4-7", PlatformAnthropic, AccountTypeAPIKey, "claude", `{"rules":[]}`, ""},
		{"deepseek-flash", PlatformDeepseek, AccountTypeAPIKey, "gpt", "", ""},
	} {
		t.Run(tc.model, func(t *testing.T) {
			a := Account{ID: 22, Platform: tc.platform, Type: tc.accountType}
			s := testPublicCatalogGateway([]Account{a})
			s.settingService = &SettingService{settingRepo: &openAIFastPolicyRepoStub{values: map[string]string{SettingKeyBetaPolicySettings: tc.beta}}}
			ctx := context.WithValue(context.Background(), ctxkey.Group, &Group{ID: 9, Platform: tc.platform})
			got, err := s.EnrichModelsListBody(ctx, []byte(`{"data":[{"id":"`+tc.model+`"}]}`), tc.platform, nil)
			require.NoError(t, err)
			m := gjson.GetBytes(got, "data.0")
			require.Equal(t, tc.protocol, m.Get("protocol").Str)
			require.NotEmpty(t, m.Get("supported_reasoning_levels").Array())
			require.NotEmpty(t, m.Get("default_reasoning_level").Str)
			if tc.expected != "" {
				require.JSONEq(t, tc.expected, m.Get("service_tiers").Raw)
			} else {
				require.Empty(t, m.Get("service_tiers").Array())
			}
		})
	}
}

func TestPublicModelMetadataConflictsFailClosedAndOnlyVisibleGroupsConstrainAnID(t *testing.T) {
	a := Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"model_mapping": map[string]any{"shared": "gpt-6.2-sol", "first": "gpt-6.2-sol", "conflict": "gpt-6.2-sol"}}}
	a.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{Models: map[string]UpstreamModelMetadata{"gpt-6.2-sol": {
		InputModalities: []string{"text"}, SupportedReasoningLevels: []string{"low"},
	}}})
	b := Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"model_mapping": map[string]any{"conflict": "gpt-6.2-sol"}}}
	b.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{Models: map[string]UpstreamModelMetadata{"gpt-6.2-sol": {
		InputModalities: []string{"image"}, SupportedReasoningLevels: []string{"high"},
	}}})
	c := Account{ID: 3, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Credentials: map[string]any{"model_mapping": map[string]any{"shared": "claude-opus-5", "first": "claude-opus-5"}}}
	c.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{Models: map[string]UpstreamModelMetadata{"claude-opus-5": {
		InputModalities: []string{"text", "image"}, ContextWindow: 72000, MaxOutputTokens: 4096, SupportedReasoningLevels: []string{"high", "low"},
	}}})
	s := testPublicCatalogGateway(nil)
	s.accountRepo = codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{9: {a, b}, 10: {c}}}
	s.billingService = &BillingService{}
	ctx := WithModelsListGroups(context.Background(), []ModelsListGroup{
		{Group: &Group{ID: 9, Platform: PlatformOpenAI}, ModelIDs: []string{"shared", "first", "conflict", "unknown"}},
		{Group: &Group{ID: 10, Platform: PlatformAnthropic}, ModelIDs: []string{"shared"}},
	})
	got, err := s.EnrichModelsListBody(ctx, []byte(`{"data":[{"id":"shared"},{"id":"first"},{"id":"conflict"},{"id":"unknown"}]}`), PlatformOpenAI, nil)
	require.NoError(t, err)
	require.Empty(t, gjson.GetBytes(got, "data.0.service_tiers").Array())
	require.False(t, gjson.GetBytes(got, "data.0.protocol").Exists())
	require.JSONEq(t, `["text"]`, gjson.GetBytes(got, "data.0.input_modalities").Raw)
	require.JSONEq(t, `["low"]`, gjson.GetBytes(got, "data.0.supported_reasoning_levels").Raw)
	require.EqualValues(t, 72000, gjson.GetBytes(got, "data.0.context_window").Int())
	require.EqualValues(t, 4096, gjson.GetBytes(got, "data.0.max_output_tokens").Int())
	require.Equal(t, "gpt", gjson.GetBytes(got, "data.1.protocol").Str)
	require.Equal(t, "priority", gjson.GetBytes(got, "data.1.service_tiers.0.id").Str)
	m := gjson.GetBytes(got, "data.2")
	require.JSONEq(t, `["text"]`, m.Get("input_modalities").Raw)
	require.JSONEq(t, `[]`, m.Get("supported_reasoning_levels").Raw)
	require.Equal(t, "false", m.Get("capabilities.reasoning").Raw)
	require.False(t, m.Get("default_reasoning_level").Exists())
	require.False(t, gjson.GetBytes(got, "data.3.input_modalities").Exists())
	require.False(t, gjson.GetBytes(got, "data.3.supported_reasoning_levels").Exists())
}

func TestPublicModelMetadataRoutedAccountsStillConstrainedByFallback(t *testing.T) {
	primary := Account{ID: 11, Platform: PlatformAnthropic, Type: AccountTypeAPIKey}
	fallback := Account{ID: 12, Platform: PlatformAnthropic, Type: AccountTypeBedrock}
	fallback.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{Models: map[string]UpstreamModelMetadata{"claude-opus-5": {
		ContextWindow: 100000, MaxOutputTokens: 30000, InputModalities: []string{"text"},
	}}})
	s := testPublicCatalogGateway([]Account{primary, fallback})
	s.settingService = &SettingService{settingRepo: &openAIFastPolicyRepoStub{values: map[string]string{SettingKeyBetaPolicySettings: `{"rules":[]}`}}}
	ctx := context.WithValue(context.Background(), ctxkey.Group, &Group{ID: 9, Platform: PlatformAnthropic, ModelRoutingEnabled: true, ModelRouting: map[string][]int64{"claude-opus-5": {11}}})
	got, err := s.EnrichModelsListBody(ctx, []byte(`{"data":[{"id":"claude-opus-5"}]}`), PlatformAnthropic, nil)
	require.NoError(t, err)
	m := gjson.GetBytes(got, "data.0")
	require.Empty(t, m.Get("service_tiers").Array())
	require.EqualValues(t, 100000, m.Get("context_window").Int())
	require.EqualValues(t, 30000, m.Get("max_output_tokens").Int())
	require.JSONEq(t, `["text"]`, m.Get("input_modalities").Raw)
}

func TestPublicModelMetadataPinnedLimitsKeepSmallerPositiveBound(t *testing.T) {
	a := Account{ID: 11, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	a.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{Models: map[string]UpstreamModelMetadata{"gpt-6.2-sol": {ContextWindow: 80000, MaxOutputTokens: 32768}, "gpt-6.3-astra": {ContextWindow: 500000, MaxOutputTokens: 65536}}})
	s := testPublicCatalogGateway([]Account{a})
	ctx := WithModelsListGroups(context.Background(), []ModelsListGroup{{Group: &Group{ID: 9, Platform: PlatformOpenAI}}})
	got, err := s.EnrichModelsListBody(ctx, []byte(`{"data":[{"id":"gpt-6.2-sol","context_window":500000,"max_output_tokens":65536},{"id":"gpt-6.3-astra","context_window":80000,"max_output_tokens":32768}]}`), PlatformOpenAI, nil)
	require.NoError(t, err)
	for _, m := range gjson.GetBytes(got, "data").Array() {
		require.EqualValues(t, 80000, m.Get("context_window").Int())
		require.EqualValues(t, 32768, m.Get("max_output_tokens").Int())
	}
}

func TestPublicModelMetadataNativeFastIDDependsOnProtocol(t *testing.T) {
	for _, tc := range []struct{ platform, model, id string }{
		{PlatformAnthropic, "claude-opus-5", "fast"},
		{PlatformOpenAI, "gpt-6.3-astra", "priority"},
	} {
		a := Account{ID: 11, Platform: tc.platform, Type: AccountTypeAPIKey}
		s := testPublicCatalogGateway([]Account{a})
		s.settingService = &SettingService{settingRepo: &openAIFastPolicyRepoStub{values: map[string]string{SettingKeyBetaPolicySettings: `{"rules":[]}`}}}
		ctx := WithModelsListGroups(context.Background(), []ModelsListGroup{{Group: &Group{ID: 9, Platform: tc.platform}}})
		got, err := s.EnrichModelsListBody(ctx, []byte(`{"data":[{"id":"`+tc.model+`","service_tiers":[{"id":"fast"}]}]}`), tc.platform, nil)
		require.NoError(t, err)
		require.Equal(t, tc.id, gjson.GetBytes(got, "data.0.service_tiers.0.id").Str)
	}
}

func TestPublicModelMetadataPinnedExplicitFieldsCannotBeWidenedByDefaults(t *testing.T) {
	s := testPublicCatalogGateway([]Account{{ID: 31, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}})
	ctx := WithModelsListGroups(context.Background(), []ModelsListGroup{{Group: &Group{ID: 9, Platform: PlatformOpenAI}}})
	got, err := s.EnrichModelsListBody(ctx, []byte(`{"data":[{"id":"gpt-6.2-sol","service_tiers":[],"supported_reasoning_levels":[{"effort":"high"}],"capabilities":{"tool_call":true}}, {"id":"text-embedding-3-large"}]}`), PlatformOpenAI, nil)
	require.NoError(t, err)
	m := gjson.GetBytes(got, "data.0")
	require.Empty(t, m.Get("service_tiers").Array())
	require.JSONEq(t, `["high"]`, m.Get("supported_reasoning_levels").Raw)
	require.Equal(t, "high", m.Get("default_reasoning_level").Str)
	require.True(t, m.Get("capabilities.tool_call").Bool())
	require.False(t, gjson.GetBytes(got, "data.1.protocol").Exists())
}

type publicModelPoolRepo struct {
	codexModelsVisibilityAccountRepo
	calls int
}

func (r *publicModelPoolRepo) ListSchedulerSnapshotPoolAccounts(_ context.Context, gid *int64, _ []string, _ bool) ([]Account, error) {
	r.calls++
	return []Account{{ID: 12, Type: AccountTypeAPIKey, Platform: PlatformOpenAI, Credentials: map[string]any{"base_url": "https://relay.example/v1"}}}, nil
}

func TestPublicModelMetadataLegacyPoolLoadsCompleteAccountsOnce(t *testing.T) {
	// The production availability projection omits base_url, plan_type and
	// upstream_model_metadata. It cannot establish official entitlements.
	repo := &publicModelPoolRepo{codexModelsVisibilityAccountRepo: codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{9: {{ID: 12, Type: AccountTypeAPIKey, Platform: PlatformOpenAI}}}}}
	s := testPublicCatalogGateway(nil)
	s.accountRepo = repo
	ctx := context.WithValue(context.Background(), ctxkey.Group, &Group{ID: 9, Platform: PlatformOpenAI})
	data := []map[string]string{{"id": "gpt-6.2-sol"}, {"id": "gpt-6.2-astra"}, {"id": "gpt-6.3-astra"}}
	for i := len(data); i < 477; i++ {
		data = append(data, map[string]string{"id": fmt.Sprintf("model-%d", i)})
	}
	body, err := json.Marshal(map[string]any{"data": data})
	require.NoError(t, err)
	got, err := s.EnrichModelsListBody(ctx, body, PlatformOpenAI, nil)
	require.NoError(t, err)
	require.EqualValues(t, 477, gjson.GetBytes(got, "data.#").Int())
	require.NotContains(t, string(got), "ultrafast")
	require.Equal(t, 1, repo.calls)
}

func TestPublicModelMetadataExcludesIneligibleChatAccounts(t *testing.T) {
	embeddingOnly := Account{ID: 12, Type: AccountTypeAPIKey, Platform: PlatformOpenAI, Credentials: map[string]any{"openai_capabilities": []string{"embeddings"}}}
	s := testPublicCatalogGateway([]Account{embeddingOnly})
	ctx := context.WithValue(context.Background(), ctxkey.Group, &Group{ID: 9, Platform: PlatformOpenAI})
	got, err := s.EnrichModelsListBody(ctx, []byte(`{"data":[{"id":"gpt-6.2-sol"}]}`), PlatformOpenAI, nil)
	require.NoError(t, err)
	require.Empty(t, gjson.GetBytes(got, "data.0.service_tiers").Array())
}

func TestPublicModelMetadataUnknownRemainsUndeclared(t *testing.T) {
	s := testPublicCatalogGateway([]Account{{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}})
	ctx := context.WithValue(context.Background(), ctxkey.Group, &Group{ID: 9, Platform: PlatformOpenAI})
	got, err := s.EnrichModelsListBody(ctx, []byte(`{"data":[{"id":"gpt-undocumented"},{"id":"acme-proxy"}]}`), PlatformOpenAI, nil)
	require.NoError(t, err)
	for _, m := range gjson.GetBytes(got, "data").Array() {
		for _, key := range []string{"context_window", "input_modalities", "supported_reasoning_levels", "service_tiers"} {
			require.False(t, m.Get(key).Exists(), "%s %s", m.Get("id").Str, key)
		}
	}
}
