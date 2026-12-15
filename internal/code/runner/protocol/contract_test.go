package protocol

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
)

func TestPairingBindsManifest(t *testing.T) {
	t.Parallel()
	m := Manifest{
		Name:          "app",
		Source:        "local",
		Version:       "1",
		Providers:     []string{"a"},
		PackageDigest: Digest([]byte("package")),
		RuntimeDigest: Digest([]byte("runtime")),
		Permissions:   Permissions{Files: []string{}, Origins: []string{}, Executables: []string{}},
	}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	p := Pairing{BuildDigest: m.Digest(), Provider: "a", Placement: Managed, Fingerprint: Digest([]byte("device")), SettingsDigest: Digest([]byte("settings"))}
	if !p.Matches(m) {
		t.Fatal("valid pairing refused")
	}
	updated := m
	updated.Permissions.Origins = []string{"https://example.test"}
	if updated.Validate() != nil || p.Matches(updated) || updated.Family("a") != m.Family("a") || m.Family("a") == m.Family("b") {
		t.Fatal("permission change must invalidate pairing but keep provider family")
	}
	missing := m
	missing.Permissions.Files = nil
	if missing.Validate() == nil {
		t.Error("accepted implicit permissions")
	}
	invalid := m
	invalid.RuntimeDigest = "latest"
	if invalid.Validate() == nil {
		t.Error("accepted mutable runtime")
	}
	paired := p
	paired.Placement = Paired
	if !paired.Matches(m) {
		t.Fatal("paired placement refused")
	}
	unknown, wrong, malformed := p, p, p
	unknown.Provider = "b"
	wrong.Placement = "other"
	malformed.Fingerprint = "bad"
	if unknown.Matches(m) || wrong.Matches(m) || malformed.Matches(m) {
		t.Error("invalid pairing accepted")
	}
}

func TestResponseMediaAndDigest(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"Application/JSON; charset=utf-8": "application/json",
		"application/problem+json":        "application/problem+json",
		"text/event-stream":               "text/event-stream",
		"text/html":                       "",
		"text/json":                       "",
		"application/json; broken":        "",
	} {
		if got := MediaType(http.Header{"Content-Type": {raw}}); got != want {
			t.Error(raw, got)
		}
	}
	if got, err := DigestReader(strings.NewReader("abc")); err != nil || got != Digest([]byte("abc")) {
		t.Fatal(got, err)
	}
	if got, err := DigestReader(iotest.ErrReader(io.ErrUnexpectedEOF)); err == nil || got != "" {
		t.Error(got, err)
	}
}
