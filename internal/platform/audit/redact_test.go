package audit

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRedactPayload(t *testing.T) {
	t.Parallel()

	t.Run("nil and empty return nil", func(t *testing.T) {
		for _, in := range []any{nil, json.RawMessage(nil), json.RawMessage("null"), []byte("   ")} {
			if got := RedactPayload(in); got != nil {
				t.Fatalf("RedactPayload(%v) = %s, want nil", in, got)
			}
		}
	})

	t.Run("strips secrets, raw keys, password hashes, and private keys while keeping governance fields", func(t *testing.T) {
		input := map[string]any{
			"id":                        "key-123",
			"name":                      "prod-key",
			"role":                      "operator",
			"max_budget":                2000,
			"token_limit":               100000,
			"actor_management_token_id": "tok-123",
			"key_prefix":                "olp_abc",
			"api_key":                   "olp_secret_raw_key_value",
			"secret":                    "super-secret",
			"client_secret":             "oidc-client-secret",
			"password_hash":             "$argon2id$v=19$...",
			"password_digest":           "deadbeef",
			"private_key":               "-----BEGIN PRIVATE KEY-----\nMIIE...\n-----END PRIVATE KEY-----",
			"saml_key":                  "saml-private-key",
			"access_token":              "tok-raw",
			"digest":                    "sha256-digest",
			"nested": map[string]any{
				"enabled":        true,
				"webhook_secret": "whsec_123",
				"sp_private_pem": "-----BEGIN RSA PRIVATE KEY-----\nabc\n-----END RSA PRIVATE KEY-----",
				"unlabeled_raw":  "olpm_1234567890abcdef",
				"pem_value":      "-----BEGIN EC PRIVATE KEY-----\nxyz\n-----END EC PRIVATE KEY-----",
				"allowed_models": []string{"gpt-4o", "sk-live-secret-in-array"},
			},
		}

		raw := RedactPayload(input)
		if raw == nil {
			t.Fatal("expected non-nil redacted payload")
		}
		text := string(raw)
		for _, forbidden := range []string{
			"olp_secret_raw_key_value",
			"super-secret",
			"oidc-client-secret",
			"$argon2id$",
			"deadbeef",
			"BEGIN PRIVATE KEY",
			"BEGIN RSA PRIVATE KEY",
			"BEGIN EC PRIVATE KEY",
			"saml-private-key",
			"tok-raw",
			"sha256-digest",
			"whsec_123",
			"olpm_1234567890abcdef",
			"sk-live-secret-in-array",
		} {
			if strings.Contains(text, forbidden) {
				t.Fatalf("redacted payload leaked %q: %s", forbidden, text)
			}
		}

		var got map[string]any
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("unmarshal redacted payload: %v", err)
		}
		if got["name"] != "prod-key" || got["role"] != "operator" || got["max_budget"] != float64(2000) || got["token_limit"] != float64(100000) || got["actor_management_token_id"] != "tok-123" {
			t.Fatalf("governance fields were unexpectedly modified: %+v", got)
		}
		nested := got["nested"].(map[string]any)
		if nested["enabled"] != true {
			t.Fatalf("nested.enabled missing: %+v", nested)
		}
		models := nested["allowed_models"].([]any)
		if len(models) != 2 || models[0] != "gpt-4o" || models[1] != "[REDACTED]" {
			t.Fatalf("unexpected allowed_models: %+v", models)
		}
	})

	t.Run("enforces 64 KiB cap before insert", func(t *testing.T) {
		huge := map[string]any{
			"blob": strings.Repeat("a", MaxPayloadBytes+100),
		}
		raw := RedactPayload(huge)
		if raw == nil {
			t.Fatal("expected truncated summary payload")
		}
		if pgJSONBTextSize(raw) > MaxPayloadBytes {
			t.Fatalf("payload exceeded 64 KiB cap: %d bytes", pgJSONBTextSize(raw))
		}
		var got map[string]any
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("unmarshal truncated payload: %v", err)
		}
		if got["_truncated"] != true {
			t.Fatalf("expected _truncated=true, got %+v", got)
		}
	})
}
