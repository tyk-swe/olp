package code

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

var (
	exactSemverPinRe     = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$`)
	exactChangelistPinRe = regexp.MustCompile(`^[0-9]+$`)
)

type qualificationClientsManifest struct {
	Dependencies map[string]string `json:"dependencies"`
}

type nonNPMClientEntry struct {
	Version    string `json:"version"`
	Changelist string `json:"changelist,omitempty"`
	VerifiedAt string `json:"verified_at"`
}

type nonNPMClientsManifest struct {
	Clients map[string]nonNPMClientEntry `json:"clients"`
}

type trackedNonNPMClient struct {
	Version    string
	Changelist string
}

func verifyClientVersionPins(deps map[string]string, tracked map[string]string) error {
	for pkg, gotVersion := range tracked {
		rawPin, ok := deps[pkg]
		if !ok {
			return fmt.Errorf("qualification clients manifest is missing tracked package %q", pkg)
		}
		pin := strings.TrimSpace(rawPin)
		if pin == "" || pin != rawPin || !exactSemverPinRe.MatchString(pin) {
			return fmt.Errorf("qualification clients manifest package %q must use an exact version pin, got %q", pkg, rawPin)
		}
		if gotVersion != pin {
			return fmt.Errorf("client identity constant for %q is %q, want %q from tests/qualification/clients/package.json", pkg, gotVersion, pin)
		}
	}
	return nil
}

func verifyNonNPMClientVersions(entries map[string]nonNPMClientEntry, tracked map[string]trackedNonNPMClient) error {
	for name, want := range tracked {
		entry, ok := entries[name]
		if !ok {
			return fmt.Errorf("non-npm clients manifest is missing tracked client %q", name)
		}
		pin := strings.TrimSpace(entry.Version)
		if pin == "" || pin != entry.Version || !exactSemverPinRe.MatchString(pin) {
			return fmt.Errorf("non-npm clients manifest client %q must use an exact version pin, got %q", name, entry.Version)
		}
		if want.Version != pin {
			return fmt.Errorf("client identity version for %q is %q, want %q from tests/qualification/clients/non-npm-clients.json", name, want.Version, pin)
		}
		if want.Changelist != "" {
			cl := strings.TrimSpace(entry.Changelist)
			if cl == "" || cl != entry.Changelist || !exactChangelistPinRe.MatchString(cl) {
				return fmt.Errorf("non-npm clients manifest client %q must use an exact numeric changelist pin, got %q", name, entry.Changelist)
			}
			if want.Changelist != cl {
				return fmt.Errorf("client identity changelist for %q is %q, want %q from tests/qualification/clients/non-npm-clients.json", name, want.Changelist, cl)
			}
		}
		if _, err := time.Parse(time.DateOnly, strings.TrimSpace(entry.VerifiedAt)); err != nil {
			return fmt.Errorf("non-npm clients manifest client %q must have a valid YYYY-MM-DD verified_at date, got %q", name, entry.VerifiedAt)
		}
	}
	return nil
}

func TestClientIdentityVersionsMatchQualificationManifest(t *testing.T) {
	t.Parallel()

	manifestPath := filepath.Join("..", "..", "tests", "qualification", "clients", "package.json")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read %s: %v", manifestPath, err)
	}
	var manifest qualificationClientsManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("parse %s: %v", manifestPath, err)
	}
	tracked := map[string]string{
		"@anthropic-ai/claude-code": ClaudeCLIVersion,
		"@openai/codex":             CodexTUIVersion,
		"opencode-ai":               OpenCodeVersion,
	}
	if err := verifyClientVersionPins(manifest.Dependencies, tracked); err != nil {
		t.Fatal(err)
	}

	nonNPMPath := filepath.Join("..", "..", "tests", "qualification", "clients", "non-npm-clients.json")
	nonNPMRaw, err := os.ReadFile(nonNPMPath)
	if err != nil {
		t.Fatalf("read %s: %v", nonNPMPath, err)
	}
	var nonNPMManifest nonNPMClientsManifest
	if err := json.Unmarshal(nonNPMRaw, &nonNPMManifest); err != nil {
		t.Fatalf("parse %s: %v", nonNPMPath, err)
	}
	trackedNonNPM := map[string]trackedNonNPMClient{
		"antigravity":   {Version: AntigravityVersion, Changelist: AntigravityChangelist},
		"kimi-code-cli": {Version: KimiClientVersion},
	}
	if err := verifyNonNPMClientVersions(nonNPMManifest.Clients, trackedNonNPM); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyNonNPMClientVersionsRejectsDriftAndInvalidPins(t *testing.T) {
	t.Parallel()

	baseEntries := func() map[string]nonNPMClientEntry {
		return map[string]nonNPMClientEntry{
			"antigravity":   {Version: AntigravityVersion, Changelist: AntigravityChangelist, VerifiedAt: "2027-01-01"},
			"kimi-code-cli": {Version: KimiClientVersion, VerifiedAt: "2027-01-01"},
		}
	}
	tracked := map[string]trackedNonNPMClient{
		"antigravity":   {Version: AntigravityVersion, Changelist: AntigravityChangelist},
		"kimi-code-cli": {Version: KimiClientVersion},
	}

	t.Run("antigravity version drift", func(t *testing.T) {
		t.Parallel()
		entries := baseEntries()
		e := entries["antigravity"]
		e.Version = "9.9.9"
		entries["antigravity"] = e
		err := verifyNonNPMClientVersions(entries, tracked)
		if err == nil || !strings.Contains(err.Error(), "antigravity") {
			t.Fatalf("expected antigravity version drift error, got %v", err)
		}
	})

	t.Run("antigravity changelist drift", func(t *testing.T) {
		t.Parallel()
		entries := baseEntries()
		e := entries["antigravity"]
		e.Changelist = "9999999999"
		entries["antigravity"] = e
		err := verifyNonNPMClientVersions(entries, tracked)
		if err == nil || !strings.Contains(err.Error(), "changelist") {
			t.Fatalf("expected antigravity changelist drift error, got %v", err)
		}
	})

	t.Run("kimi version drift", func(t *testing.T) {
		t.Parallel()
		entries := baseEntries()
		e := entries["kimi-code-cli"]
		e.Version = "3.0.0"
		entries["kimi-code-cli"] = e
		err := verifyNonNPMClientVersions(entries, tracked)
		if err == nil || !strings.Contains(err.Error(), "kimi-code-cli") {
			t.Fatalf("expected kimi-code-cli version drift error, got %v", err)
		}
	})

	t.Run("missing client", func(t *testing.T) {
		t.Parallel()
		entries := baseEntries()
		delete(entries, "kimi-code-cli")
		err := verifyNonNPMClientVersions(entries, tracked)
		if err == nil || !strings.Contains(err.Error(), "missing tracked client") {
			t.Fatalf("expected missing client error, got %v", err)
		}
	})

	t.Run("ranged pin", func(t *testing.T) {
		t.Parallel()
		entries := baseEntries()
		e := entries["kimi-code-cli"]
		e.Version = "^" + KimiClientVersion
		entries["kimi-code-cli"] = e
		err := verifyNonNPMClientVersions(entries, tracked)
		if err == nil || !strings.Contains(err.Error(), "exact version pin") {
			t.Fatalf("expected exact version pin error, got %v", err)
		}
	})

	t.Run("invalid verified_at", func(t *testing.T) {
		t.Parallel()
		entries := baseEntries()
		e := entries["antigravity"]
		e.VerifiedAt = "not-a-date"
		entries["antigravity"] = e
		err := verifyNonNPMClientVersions(entries, tracked)
		if err == nil || !strings.Contains(err.Error(), "verified_at") {
			t.Fatalf("expected verified_at error, got %v", err)
		}
	})
}

func TestVerifyClientVersionPinsRejectsMissingOrRangedPins(t *testing.T) {
	t.Parallel()

	tracked := map[string]string{
		"@anthropic-ai/claude-code": "2.1.358",
		"@openai/codex":             "0.180.0",
		"opencode-ai":               "1.19.6",
	}

	t.Run("missing package", func(t *testing.T) {
		t.Parallel()
		err := verifyClientVersionPins(map[string]string{
			"@anthropic-ai/claude-code": "2.1.358",
			"@openai/codex":             "0.180.0",
		}, tracked)
		if err == nil || !strings.Contains(err.Error(), "opencode-ai") {
			t.Fatalf("expected missing package error for opencode-ai, got %v", err)
		}
	})

	for _, ranged := range []string{"^2.1.358", "~2.1.358", ">=2.1.358", "=2.1.358", "*", ""} {
		t.Run("range_"+ranged, func(t *testing.T) {
			t.Parallel()
			err := verifyClientVersionPins(map[string]string{
				"@anthropic-ai/claude-code": ranged,
				"@openai/codex":             "0.180.0",
				"opencode-ai":               "1.19.6",
			}, tracked)
			if err == nil || !strings.Contains(err.Error(), "exact version pin") {
				t.Fatalf("expected exact version pin error for %q, got %v", ranged, err)
			}
		})
	}
}
