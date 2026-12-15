package protocol

import (
	"strings"
	"testing"
)

func TestSensitiveMatchesEnvPrefixCaseInsensitively(t *testing.T) {
	t.Parallel()
	for _, name := range []string{".env.local", ".ENV.local", ".Env.Production"} {
		if !Sensitive(name) {
			t.Errorf("Sensitive(%q) = false, want true", name)
		}
	}
}

func TestExactOrigins(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw, address string
	}{
		{"https://EXAMPLE.test", "example.test:443"},
		{"http://localhost:8080", "localhost:8080"},
		{"http://[::1]:7000", "[::1]:7000"},
		{"http://127.0.0.2:80", "127.0.0.2:80"},
	} {
		o, err := ParseOrigin(tc.raw)
		if err != nil || o.Address != tc.address || o.Scheme != strings.Split(tc.raw, ":")[0] {
			t.Error(tc, o, err)
		}
	}
	for _, raw := range []string{
		"http://example.test:80",
		"http://localhost",
		"https://example.test/",
		"https://user@example.test",
		"https://example.test?",
		"https://example.test#",
		"https://example.test.",
		"https://example.test:",
		"https://example.test:0",
		"https://example.test:01",
		"https://example.test:65536",
		"https://[example.test]",
		"http://10.1.2.3:80",
	} {
		if _, err := ParseOrigin(raw); err == nil {
			t.Error(raw)
		}
	}
}

func TestGrantRestrictions(t *testing.T) {
	t.Parallel()
	valid := Permissions{Files: []string{"/home/me/.config/app/settings", "/opt/tool/data"}, Executables: []string{"/usr/local/bin/tool", "/bin/helper"}}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{
		"relative/path",
		"/home/me",
		"/home/me/../data",
		"/etc/app/data",
		"/home/me/.SSH/key",
		"/home/me/.config/app/Tokens.json",
		"/opt/app/.env.local",
		"/opt/app/service.sock",
		"/var/lib/app/data",
		"/usr/bin/tool",
		"/bin/tool",
		"/opt/app/a:b",
		"/opt/app/x\n",
	} {
		if (Permissions{Files: []string{file}}).Validate() == nil {
			t.Error(file)
		}
	}
	for _, exes := range [][]string{
		{"/bin/sh"},
		{"/usr/bin/busybox"},
		{"/usr/bin/bun"},
		{"/opt/app/olp-runner"},
		{"/home/me/.config/app/tool"},
		{"/bin/tool", "/usr/bin/tool"},
	} {
		if (Permissions{Executables: exes}).Validate() == nil {
			t.Error(exes)
		}
	}
}
