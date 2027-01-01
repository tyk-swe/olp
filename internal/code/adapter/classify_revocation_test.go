package adapter_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
)

func TestClassifyPermanentRevocationAllAdapters(t *testing.T) {
	now := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)

	cases := []struct {
		name           string
		adapter        code.Adapter
		path           string
		status         int
		body           string
		wantEnvelope   string
		wantDeactivate bool
	}{
		// Codex
		{
			name:           "codex 401 account_deactivated",
			adapter:        code.AdapterCodex,
			path:           "responses",
			status:         http.StatusUnauthorized,
			body:           `{"error":{"type":"account_deactivated","message":"Your account has been deactivated"}}`,
			wantEnvelope:   "codex_account_deactivated",
			wantDeactivate: true,
		},
		{
			name:           "codex 403 account_suspended",
			adapter:        code.AdapterCodex,
			path:           "responses",
			status:         http.StatusForbidden,
			body:           `{"error":{"code":"account_suspended","message":"Account suspended"}}`,
			wantEnvelope:   "codex_account_deactivated",
			wantDeactivate: true,
		},
		{
			name:           "codex 401 transient token_expired",
			adapter:        code.AdapterCodex,
			path:           "responses",
			status:         http.StatusUnauthorized,
			body:           `{"error":{"type":"authentication_error","code":"token_expired","message":"Access token expired"}}`,
			wantDeactivate: false,
		},
		// Antigravity
		{
			name:           "antigravity 403 tos_violation",
			adapter:        code.AdapterAntigravity,
			path:           "v1/chat/completions",
			status:         http.StatusForbidden,
			body:           `{"error":{"code":403,"message":"Terms of service violation","status":"PERMISSION_DENIED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"TOS_VIOLATION"}]}}`,
			wantEnvelope:   "antigravity_tos_violation",
			wantDeactivate: true,
		},
		{
			name:           "antigravity 401 account_suspended",
			adapter:        code.AdapterAntigravity,
			path:           "v1/chat/completions",
			status:         http.StatusUnauthorized,
			body:           `{"error":{"code":401,"message":"Account has been suspended","status":"UNAUTHENTICATED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"ACCOUNT_SUSPENDED"}]}}`,
			wantEnvelope:   "antigravity_account_deactivated",
			wantDeactivate: true,
		},
		{
			name:           "antigravity 401 transient unauthenticated",
			adapter:        code.AdapterAntigravity,
			path:           "v1/chat/completions",
			status:         http.StatusUnauthorized,
			body:           `{"error":{"code":401,"message":"Invalid authentication credentials","status":"UNAUTHENTICATED"}}`,
			wantDeactivate: false,
		},
		// Claude
		{
			name:           "claude 403 account disabled",
			adapter:        code.AdapterClaude,
			path:           "v1/messages",
			status:         http.StatusForbidden,
			body:           `{"type":"error","error":{"type":"permission_error","message":"Your organization has been disabled due to a terms of service violation."}}`,
			wantEnvelope:   "claude_account_deactivated",
			wantDeactivate: true,
		},
		{
			name:           "claude 401 account_suspended",
			adapter:        code.AdapterClaude,
			path:           "v1/messages",
			status:         http.StatusUnauthorized,
			body:           `{"type":"error","error":{"type":"authentication_error","code":"account_suspended","message":"Account suspended"}}`,
			wantEnvelope:   "claude_account_deactivated",
			wantDeactivate: true,
		},
		{
			name:           "claude 401 transient oauth expired",
			adapter:        code.AdapterClaude,
			path:           "v1/messages",
			status:         http.StatusUnauthorized,
			body:           `{"type":"error","error":{"type":"authentication_error","message":"OAuth token has expired."}}`,
			wantDeactivate: false,
		},
		// GLM
		{
			name:           "glm 401 account_banned",
			adapter:        code.AdapterZAICoding,
			path:           "v1/chat/completions",
			status:         http.StatusUnauthorized,
			body:           `{"error":{"code":"account_banned","message":"Account has been banned"}}`,
			wantEnvelope:   "glm_account_deactivated",
			wantDeactivate: true,
		},
		{
			name:           "glm 403 account suspended message",
			adapter:        code.AdapterZAICoding,
			path:           "v1/chat/completions",
			status:         http.StatusForbidden,
			body:           `{"error":{"code":"1112","message":"Your account has been suspended"}}`,
			wantEnvelope:   "glm_account_deactivated",
			wantDeactivate: true,
		},
		{
			name:           "glm 401 transient invalid token",
			adapter:        code.AdapterZAICoding,
			path:           "v1/chat/completions",
			status:         http.StatusUnauthorized,
			body:           `{"error":{"code":"1002","message":"Token has expired"}}`,
			wantDeactivate: false,
		},
		// Generic permission error asking the user to accept updated terms is
		// recoverable, not a permanent account deactivation.
		{
			name:           "claude 403 permission_error accept updated terms",
			adapter:        code.AdapterClaude,
			path:           "v1/messages",
			status:         http.StatusForbidden,
			body:           `{"type":"error","error":{"type":"permission_error","message":"Please accept the updated Terms of Service to continue using your account."}}`,
			wantDeactivate: false,
		},
		// Kimi
		{
			name:           "kimi 403 account_suspended",
			adapter:        code.AdapterKimiCode,
			path:           "v1/chat/completions",
			status:         http.StatusForbidden,
			body:           `{"error":{"type":"account_suspended","message":"Your account is suspended"}}`,
			wantEnvelope:   "kimi_account_deactivated",
			wantDeactivate: true,
		},
		{
			name:           "kimi 401 messages envelope disabled",
			adapter:        code.AdapterKimiCode,
			path:           "v1/messages",
			status:         http.StatusUnauthorized,
			body:           `{"type":"error","error":{"type":"permission_error","message":"Your account has been disabled"}}`,
			wantEnvelope:   "kimi_account_deactivated",
			wantDeactivate: true,
		},
		{
			name:           "kimi 401 transient auth failure",
			adapter:        code.AdapterKimiCode,
			path:           "v1/chat/completions",
			status:         http.StatusUnauthorized,
			body:           `{"error":{"type":"invalid_authentication_error","message":"Invalid API key"}}`,
			wantDeactivate: false,
		},
		// MiniMax
		{
			name:           "minimax 403 base_resp account suspended",
			adapter:        code.AdapterMiniMaxPlan,
			path:           "v1/chat/completions",
			status:         http.StatusForbidden,
			body:           `{"base_resp":{"status_code":1004,"status_msg":"account has been suspended"}}`,
			wantEnvelope:   "minimax_account_deactivated",
			wantDeactivate: true,
		},
		{
			name:           "minimax 401 error account_deactivated",
			adapter:        code.AdapterMiniMaxPlan,
			path:           "v1/messages",
			status:         http.StatusUnauthorized,
			body:           `{"type":"error","error":{"type":"account_deactivated","message":"Account deactivated"}}`,
			wantEnvelope:   "minimax_account_deactivated",
			wantDeactivate: true,
		},
		{
			name:           "minimax 401 transient login fail",
			adapter:        code.AdapterMiniMaxPlan,
			path:           "v1/chat/completions",
			status:         http.StatusUnauthorized,
			body:           `{"base_resp":{"status_code":1004,"status_msg":"login fail: token expired"}}`,
			wantDeactivate: false,
		},
		// Qwen
		{
			name:           "qwen 403 account_suspended",
			adapter:        code.AdapterQwenTokenPlan,
			path:           "v1/chat/completions",
			status:         http.StatusForbidden,
			body:           `{"code":"account_suspended","message":"Account has been suspended"}`,
			wantEnvelope:   "qwen_account_deactivated",
			wantDeactivate: true,
		},
		{
			name:           "qwen 401 nested error account_banned",
			adapter:        code.AdapterQwenTokenPlan,
			path:           "v1/chat/completions",
			status:         http.StatusUnauthorized,
			body:           `{"error":{"code":"account_banned","message":"Account banned"}}`,
			wantEnvelope:   "qwen_account_deactivated",
			wantDeactivate: true,
		},
		{
			name:           "qwen 401 transient invalid api key",
			adapter:        code.AdapterQwenTokenPlan,
			path:           "v1/chat/completions",
			status:         http.StatusUnauthorized,
			body:           `{"code":"InvalidApiKey","message":"Invalid API-key provided."}`,
			wantDeactivate: false,
		},
		// OpenCodeGo
		{
			name:           "opencode 401 account_deactivated",
			adapter:        code.AdapterOpenCodeGo,
			path:           "v1/chat/completions",
			status:         http.StatusUnauthorized,
			body:           `{"error":{"type":"account_deactivated","message":"Account has been deactivated"}}`,
			wantEnvelope:   "opencode_account_deactivated",
			wantDeactivate: true,
		},
		{
			name:           "opencode 403 permission_error with suspension message",
			adapter:        code.AdapterOpenCodeGo,
			path:           "v1/chat/completions",
			status:         http.StatusForbidden,
			body:           `{"error":{"type":"permission_error","message":"Your account has been suspended for terms of service violations"}}`,
			wantEnvelope:   "opencode_account_deactivated",
			wantDeactivate: true,
		},
		{
			name:           "opencode 401 transient unauthorized",
			adapter:        code.AdapterOpenCodeGo,
			path:           "v1/chat/completions",
			status:         http.StatusUnauthorized,
			body:           `{"error":{"type":"authentication_error","code":"invalid_token","message":"Token expired"}}`,
			wantDeactivate: false,
		},
		// OpenDesignGo
		{
			name:           "opendesign 401 account_revoked",
			adapter:        code.AdapterOpenDesignGo,
			path:           "v1/chat/completions",
			status:         http.StatusUnauthorized,
			body:           `{"error":{"code":"account_revoked","message":"Account revoked"}}`,
			wantEnvelope:   "opendesign_account_deactivated",
			wantDeactivate: true,
		},
		{
			name:           "opendesign 403 string error account_suspended",
			adapter:        code.AdapterOpenDesignGo,
			path:           "v1/chat/completions",
			status:         http.StatusForbidden,
			body:           `{"error":"account_suspended","message":"Your account has been suspended"}`,
			wantEnvelope:   "opendesign_account_deactivated",
			wantDeactivate: true,
		},
		{
			name:           "opendesign 401 transient unauthorized",
			adapter:        code.AdapterOpenDesignGo,
			path:           "v1/chat/completions",
			status:         http.StatusUnauthorized,
			body:           `{"error":{"code":"unauthorized","message":"Session token expired"}}`,
			wantDeactivate: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			vendor, ok := adapter.Lookup(tc.adapter)
			if !ok {
				t.Fatalf("vendor %s missing", tc.adapter)
			}
			endpoint, ok := vendor.Endpoint(tc.path)
			if !ok {
				t.Fatalf("endpoint %s missing for %s", tc.path, tc.adapter)
			}
			got, classified := vendor.Classify(endpoint, tc.status, []byte(tc.body), http.Header{}, now)
			if tc.wantDeactivate {
				if !classified || !got.DeactivateCredential || !got.SuppressFallback || !got.RetryAt.IsZero() || got.Class != code.CooldownEntitlement || got.Scope != adapter.ScopeCredential || got.Envelope != tc.wantEnvelope {
					t.Fatalf("Classify = %+v, %v; want DeactivateCredential=true, SuppressFallback=true, zero RetryAt, envelope=%q", got, classified, tc.wantEnvelope)
				}
				return
			}
			if got.DeactivateCredential {
				t.Fatalf("Classify = %+v, %v; want DeactivateCredential=false for transient auth error", got, classified)
			}
		})
	}
}
