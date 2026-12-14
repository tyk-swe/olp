package providers

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/release"
)

func decodeJSONValue(t *testing.T, raw []byte) any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		t.Fatalf("decode JSON %s: %v", raw, err)
	}
	return value
}

func assertJSONEqual(t *testing.T, got []byte, want string) {
	t.Helper()
	if !reflect.DeepEqual(decodeJSONValue(t, got), decodeJSONValue(t, []byte(want))) {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestDefaultSlotSelection(t *testing.T) {
	t.Parallel()

	for name, slots := range map[string][]slotRow{
		"no slots":   nil,
		"no default": {{ID: "slot-1"}, {ID: "slot-2"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			slot, err := defaultSlot(slots)
			if slot != nil {
				t.Fatalf("slot = %+v, want nil", slot)
			}
			problem, ok := errors.AsType[*problem.Problem](err)
			if !ok || problem.Status != 422 || problem.Code != "credential_required" {
				t.Fatalf("err = %#v, want 422 credential_required", err)
			}
		})
	}

	t.Run("returns default slot when present", func(t *testing.T) {
		t.Parallel()
		slots := []slotRow{{ID: "slot-1", Default: false}, {ID: "slot-2", Default: true}}
		slot, err := defaultSlot(slots)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if slot == nil || slot.ID != "slot-2" {
			t.Fatalf("slot = %+v, want slot-2", slot)
		}
	})
}

func TestCredentialNormalizationAndSourceValidation(t *testing.T) {
	t.Parallel()
	drafts := Drafts{credentialService: &credentialService{}}

	for _, value := range []string{"token", "-----BEGIN CERTIFICATE-----\nYWJj\n-----END CERTIFICATE-----", "{\n \"key\": \"value\"\n}"} {
		source, err := decodeCredential(new(value+"\r\n"), nil)
		if err != nil || source != (secrets.Sealed{Secret: value}) {
			t.Fatalf("credential normalization failed, err = %v", err)
		}
	}

	for name, source := range map[string]secrets.Credential{
		"nil":     nil,
		"unknown": struct{ secrets.Credential }{},
	} {
		t.Run("StoreCredential rejects "+name, func(t *testing.T) {
			t.Parallel()
			id, version, err := drafts.StoreCredential(t.Context(), nil, "provider-1", source)
			if err == nil {
				t.Fatalf("expected error for %s source, got id=%q version=%d", name, id, version)
			}
		})
	}
}

func TestCredentialAndNetworkRepliesKeepWireContract(t *testing.T) {
	t.Parallel()
	createdAt := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)

	t.Run("pasted credential preserves explicit null fields", func(t *testing.T) {
		t.Parallel()
		encoded, err := json.Marshal(credentialItem{
			ID:            "cred-1",
			Version:       1,
			Active:        true,
			DraftSelected: true,
			CreatedAt:     createdAt,
		})
		if err != nil {
			t.Fatal(err)
		}
		assertJSONEqual(t, encoded, `{"id":"cred-1","version":1,"active":true,"draft_selected":true,"created_at":"2026-04-01T12:00:00Z","revoked_at":null,"external_reference":null,"grant":null}`)
	})

	t.Run("grant credential encodes empty facts object and nullable timestamps", func(t *testing.T) {
		t.Parallel()
		encoded, err := json.Marshal(credentialItem{
			ID:        "cred-2",
			Version:   2,
			CreatedAt: createdAt,
			Grant: &credentialGrantItem{
				PluginDigest: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
				Principal:    "acct-1",
				Facts:        map[string]string{},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		assertJSONEqual(t, encoded, `{"id":"cred-2","version":2,"active":false,"draft_selected":false,"created_at":"2026-04-01T12:00:00Z","revoked_at":null,"external_reference":null,"grant":{"plugin_digest":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","principal":"acct-1","facts":{},"expires_at":null,"lapsed_at":null}}`)
	})

	t.Run("network credential items and mutations match contract fields", func(t *testing.T) {
		t.Parallel()
		itemJSON, err := json.Marshal(networkCredentialItem{ID: "net-1", Version: 1, CreatedAt: createdAt})
		if err != nil {
			t.Fatal(err)
		}
		assertJSONEqual(t, itemJSON, `{"id":"net-1","version":1,"created_at":"2026-04-01T12:00:00Z","revoked_at":null}`)

		createdJSON, err := json.Marshal(networkCredentialMutation{ProviderID: "prov-1", CredentialID: "net-1", ETag: "etag-1"})
		if err != nil {
			t.Fatal(err)
		}
		assertJSONEqual(t, createdJSON, `{"provider_id":"prov-1","credential_id":"net-1","etag":"etag-1"}`)

		revokedJSON, err := json.Marshal(revokedNetworkCredential{
			ProviderID:        "prov-1",
			CredentialID:      "net-1",
			ETag:              "etag-2",
			RuntimeGeneration: release.AuthorityGeneration{ID: "gen-1", Sequence: 7},
		})
		if err != nil {
			t.Fatal(err)
		}
		assertJSONEqual(t, revokedJSON, `{"provider_id":"prov-1","credential_id":"net-1","etag":"etag-2","runtime_generation":{"id":"gen-1","sequence":7}}`)
	})
}
