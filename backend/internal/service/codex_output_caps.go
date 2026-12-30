package service

import (
	"os"
	"strconv"
	"strings"
)

// codexOutputCapsEnv configures optional output-token ceilings advertised in
// the Codex model manifest. It is opt-in per deployment and per public model
// slug, for example "think=131072,max=131072". Empty or invalid entries leave
// that model's existing manifest metadata unchanged.
const codexOutputCapsEnv = "SUB2API_CODEX_OUTPUT_TOKEN_CAPS"

func configuredCodexOutputTokenCap(modelID string) int64 {
	modelID = strings.TrimSpace(modelID)
	if modelID == "" {
		return 0
	}
	for _, item := range strings.Split(os.Getenv(codexOutputCapsEnv), ",") {
		slug, raw, found := strings.Cut(item, "=")
		if !found || strings.TrimSpace(slug) != modelID {
			continue
		}
		limit, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if err == nil && limit > 0 {
			return limit
		}
	}
	return 0
}

func applyConfiguredCodexOutputTokenCap(descriptor *configuredCodexModelDescriptor, modelID string) {
	if descriptor == nil {
		return
	}
	if limit := configuredCodexOutputTokenCap(modelID); limit > 0 {
		descriptor.MaxOutputTokens = limit
	}
}
