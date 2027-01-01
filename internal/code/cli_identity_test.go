package code

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var exactSemverPinRe = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$`)

type qualificationClientsManifest struct {
	Dependencies map[string]string `json:"dependencies"`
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
