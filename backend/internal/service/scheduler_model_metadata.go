package service

import (
	"encoding/base64"
	"encoding/json"
	"strings"

	"github.com/klauspost/compress/s2"
)

// The full account keeps its original upstream snapshot. Its scheduler view
// needs only limits and enums; descriptions, prices and tool payloads stay out.
// A compressed scalar avoids materializing hundreds of JSON maps on the
// scheduling hot path. Only model discovery needs to expand it.
const schedulerModelMetadataVersion = "s2:1:"

func (a *Account) SchedulerModelMetadata() string {
	snapshot := a.GetUpstreamModelMetadataSnapshot()
	if snapshot == nil {
		return ""
	}
	protocol := "gpt"
	if a.Platform == PlatformAnthropic {
		protocol = "claude"
	}
	for id, m := range snapshot.Models {
		facts := UpstreamModelMetadata{
			ContextWindow: m.ContextWindow, MaxContextWindow: m.MaxContextWindow, MaxOutputTokens: m.MaxOutputTokens,
			InputModalities: normalizeCodexInputModalities(m.InputModalities), Reasoning: m.Reasoning,
			SupportedReasoningLevels: normalizeReasoningLevels(m.SupportedReasoningLevels), DefaultReasoningLevel: normalizeReasoningLevel(m.DefaultReasoningLevel),
		}
		if raw, ok := m.CodexToolCapabilities["service_tiers"]; ok {
			tiers := make([]map[string]string, 0, 2)
			for _, id := range publicTierIDs(raw, protocol) {
				tiers = append(tiers, map[string]string{"id": id})
			}
			encoded, _ := json.Marshal(tiers)
			facts.CodexToolCapabilities = map[string]json.RawMessage{"service_tiers": encoded}
		}
		snapshot.Models[id] = facts
	}
	body, err := json.Marshal(snapshot.Models)
	if err != nil || len(body) > int(upstreamModelsBodyLimit) {
		return ""
	}
	return schedulerModelMetadataVersion + base64.RawStdEncoding.EncodeToString(s2.Encode(nil, body))
}

func decodeSchedulerModelMetadata(value string) *UpstreamModelMetadataSnapshot {
	encoded, ok := strings.CutPrefix(value, schedulerModelMetadataVersion)
	if !ok || len(encoded) > base64.RawStdEncoding.EncodedLen(s2.MaxEncodedLen(int(upstreamModelsBodyLimit))) {
		return nil
	}
	compressed, err := base64.RawStdEncoding.DecodeString(encoded)
	if err != nil {
		return nil
	}
	size, err := s2.DecodedLen(compressed)
	if err != nil || size > int(upstreamModelsBodyLimit) {
		return nil
	}
	body, err := s2.Decode(nil, compressed)
	var snapshot UpstreamModelMetadataSnapshot
	if err != nil || json.Unmarshal(body, &snapshot.Models) != nil {
		return nil
	}
	return &snapshot
}
