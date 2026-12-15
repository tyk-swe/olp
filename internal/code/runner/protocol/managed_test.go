package protocol

import "testing"

func TestManagedEgress(t *testing.T) {
	t.Parallel()
	if EgressAllowlist.Validate() != nil || EgressPublicHTTPS.Validate() != nil || EgressMode("public").Validate() == nil {
		t.Fatal("unexpected egress modes")
	}
	if err := ValidateOrigins([]string{"https://api.example.org", "https://api.example.org:8443", "http://localhost:8080"}); err != nil {
		t.Fatal(err)
	}
	for _, origins := range [][]string{nil, {"https://api.example.org/path"}, {"http://api.example.org"}, {"https://API.example.org", "https://api.example.org:443"}} {
		if ValidateOrigins(origins) == nil {
			t.Errorf("accepted %v", origins)
		}
	}
}

func TestStageInput(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"community:@scope/plugin", "npm:@scope/plugin@^1.2.3", "git+https://example.org/repo#main:plugins/a", "https://example.org/repo.git#v1"} {
		if err := (StageInput{Source: source}).Validate(); err != nil {
			t.Errorf("%q: %v", source, err)
		}
	}
	for _, source := range []string{"", "./plugin", "/var/plugin", "community:../plugin", "npm:pkg@file.tgz", "npm:pkg@file:dir", "https://example.org/repo", "https://example.org/repo#main:../x", "git+https://user@example.org/repo#v1", "git+https://192.168.1.1/repo#v1"} {
		if (StageInput{Source: source}).Validate() == nil {
			t.Errorf("accepted %q", source)
		}
	}
}
