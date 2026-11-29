package codewire_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/codemode/codewire"
)

func TestClientIdentityResolvesOpenCodeClaudeAffinityAndGeneric(t *testing.T) {
	openCode, err := codewire.ClientIdentity(http.Header{
		"X-Opencode-Session-Id":        {"ses_child"},
		"X-Opencode-Parent-Session-Id": {"ses_root"},
	})
	if err != nil || openCode.Conversation != "ses:5fchild" || openCode.Parent != "ses:5froot" {
		t.Fatalf("openCode identity = %+v, %v", openCode, err)
	}

	claude, err := codewire.ClientIdentity(http.Header{
		"X-Claude-Code-Session-Id":      {"sess-1"},
		"X-Claude-Code-Agent-Id":        {"agent-2"},
		"X-Claude-Code-Parent-Agent-Id": {"agent-1"},
	})
	if err != nil || claude.Conversation != "sess-1/agent-2" || claude.Parent != "sess-1/agent-1" {
		t.Fatalf("claude identity = %+v, %v", claude, err)
	}

	affinityA, err := codewire.ClientIdentity(http.Header{"X-Olp-Code-Affinity": {"workspace-a"}})
	affinityB, err2 := codewire.ClientIdentity(http.Header{"X-Olp-Code-Affinity": {"workspace-a"}})
	if err != nil || err2 != nil || !strings.HasPrefix(affinityA.Conversation, "olp:affinity/") || affinityA != affinityB || !affinityA.Generic() {
		t.Fatalf("affinity = %+v / %+v, err=%v/%v", affinityA, affinityB, err, err2)
	}

	generic, err := codewire.ClientIdentity(http.Header{})
	if err != nil || !strings.HasPrefix(generic.Conversation, "olp:request/") || !generic.Generic() {
		t.Fatalf("generic = %+v, %v", generic, err)
	}

	hashed, err := codewire.ClientIdentity(http.Header{"X-Opencode-Session-Id": {"_leading-underscore"}})
	if err != nil || !strings.HasPrefix(hashed.Conversation, "h-") {
		t.Fatalf("hashed component = %+v, %v", hashed, err)
	}
}

func TestClientIdentityRejectsAmbiguousCombinations(t *testing.T) {
	cases := []http.Header{
		{"X-Opencode-Session-Id": {"s1"}, "X-Claude-Code-Session-Id": {"c1"}},
		{"X-Opencode-Session-Id": {"s1"}, "X-Olp-Code-Affinity": {"a1"}},
		{"X-Opencode-Session-Id": {"s1"}, "Thread-Id": {"t1"}},
		{"X-Claude-Code-Session-Id": {"c1"}, "X-Claude-Code-Parent-Agent-Id": {"p1"}},
		{"X-Olp-Code-Affinity": {"  spaced  "}},
		{"X-Olp-Code-Affinity": {"a", "b"}},
	}
	for i, headers := range cases {
		if _, err := codewire.ClientIdentity(headers); !isRefusal(err, 400, "code_identity_ambiguous") {
			t.Fatalf("case %d: err = %v, want 400 code_identity_ambiguous", i, err)
		}
	}
}
