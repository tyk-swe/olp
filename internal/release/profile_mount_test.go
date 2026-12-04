package release

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/tyk-swe/olp/internal/connectors/providerconfig"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestMountedProfileCannotChangePublishedSemanticsOrCredentialIdentity(t *testing.T) {
	id, slotID, credentialID, networkID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	provider := routing.Provider{
		ID: id, Enabled: true, DefaultSlotID: slotID,
		Identity: providerconfig.Identity[string]{Kind: "openai", AuthMode: "api_key", ProfileID: "openai-chat", ProfileRevision: "1", Endpoint: "https://api.openai.com/v1"},
		Options:  providerconfig.Options[string]{SemanticHeaders: map[string]string{"OpenAI-Beta": "fixture"}, Network: &egress.ConnectionOptions{CredentialID: networkID}},
		Slots:    []routing.Slot{{ID: slotID, Enabled: true, CredentialID: &credentialID}},
	}
	cfg := routing.Configuration{Identity: providerconfig.Identity[string]{Kind: provider.Kind, AuthMode: provider.AuthMode, ProfileID: provider.ProfileID, ProfileRevision: provider.ProfileRevision, Endpoint: provider.Endpoint}}
	cfg.Options.SemanticHeaders = map[string]string{"OpenAI-Beta": "fixture"}
	cfg.Options.Network = &egress.ConnectionOptions{CredentialID: networkID}
	cfg.Options.CredentialHeaders = []string{}
	mounted := MountedProvider{Configuration: cfg, Credential: []byte("api-secret"), NetworkCredential: []byte("network-secret")}
	snapshot := routing.Snapshot{Providers: map[string]routing.Provider{id: provider}}
	secrets, err := installMounted(&snapshot, map[string]MountedProvider{id: mounted})
	if err != nil {
		t.Fatal(err)
	}
	if string(secrets[credentialID]) != "api-secret" || string(secrets[networkID]) != "network-secret" {
		t.Fatal("network identity not bound to published authority")
	}
	encoded, _ := json.Marshal(mounted)
	if string(encoded) == "" || bytes.Contains(encoded, []byte("api-secret")) || bytes.Contains(encoded, []byte("network-secret")) {
		t.Fatal("mounted secrets were serialized")
	}
	mounted.Configuration.Options.SemanticHeaders = map[string]string{"OpenAI-Beta": "changed"}
	if _, err := installMounted(&snapshot, map[string]MountedProvider{id: mounted}); err == nil {
		t.Fatal("mounted semantic override was accepted")
	}
	mounted.Configuration = cfg
	mounted.Configuration.Options.Network = &egress.ConnectionOptions{CredentialID: uuid.NewString()}
	if _, err := installMounted(&snapshot, map[string]MountedProvider{id: mounted}); err == nil {
		t.Fatal("mounted network identity was not published")
	}
}
