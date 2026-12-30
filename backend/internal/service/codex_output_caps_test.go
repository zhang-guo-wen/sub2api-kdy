package service

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCodexOutputTokenCapsAreOptInPerPublicSlug(t *testing.T) {
	t.Setenv(codexOutputCapsEnv, "")
	unset := newConfiguredCodexModelDescriptor("think")
	require.Zero(t, unset.MaxOutputTokens)
	raw, err := json.Marshal(unset)
	require.NoError(t, err)
	var unsetFields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &unsetFields))
	_, exists := unsetFields["max_output_tokens"]
	require.False(t, exists, "an opt-out deployment must not gain a new output cap field")

	t.Setenv(codexOutputCapsEnv, " think = 131072, max=65536, invalid=not-a-number, zero=0, negative=-1 ")
	require.EqualValues(t, 131072, newConfiguredCodexModelDescriptor("think").MaxOutputTokens)
	require.EqualValues(t, 65536, newConfiguredCodexModelDescriptor("max").MaxOutputTokens)
	require.Zero(t, newConfiguredCodexModelDescriptor("fast").MaxOutputTokens)
	require.Zero(t, newConfiguredCodexModelDescriptor("gpt-6.2-sol").MaxOutputTokens)
}

func TestCodexManifestAppliesOutputCapToMappedPublicAlias(t *testing.T) {
	t.Setenv(codexOutputCapsEnv, "think=131072,max=131072")
	body, err := buildCodexModelsManifest(
		[]string{"think", "max", "gpt-6.2-sol"},
		nil,
		nil,
		map[string]string{"think": "gpt-6.2-sol", "max": "gpt-6.3-astra"},
		nil,
	)
	require.NoError(t, err)
	var manifest struct {
		Models []struct {
			Slug            string `json:"slug"`
			MaxOutputTokens *int64 `json:"max_output_tokens"`
		} `json:"models"`
	}
	require.NoError(t, json.Unmarshal(body, &manifest))
	require.Len(t, manifest.Models, 3)
	require.Equal(t, "think", manifest.Models[0].Slug)
	require.NotNil(t, manifest.Models[0].MaxOutputTokens)
	require.EqualValues(t, 131072, *manifest.Models[0].MaxOutputTokens)
	require.Equal(t, "max", manifest.Models[1].Slug)
	require.NotNil(t, manifest.Models[1].MaxOutputTokens)
	require.EqualValues(t, 131072, *manifest.Models[1].MaxOutputTokens)
	require.Equal(t, "gpt-6.2-sol", manifest.Models[2].Slug)
	require.Nil(t, manifest.Models[2].MaxOutputTokens, "unlisted public IDs keep their existing metadata")
}
