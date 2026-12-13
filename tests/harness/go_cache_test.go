package harness_test

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestLocalGoCacheTrim(t *testing.T) {
	t.Parallel()
	cache := t.TempDir()
	env := append(os.Environ(), "CI=", "GOENV=off", "GOCACHEPROG=", "GOFLAGS=")
	build := exec.CommandContext(t.Context(), "go", "list", "-export", "-f", "{{.Export}}", "cmp", "math/bits")
	build.Env = append(env, "GOCACHE="+cache)
	build.Stderr = os.Stderr
	out, err := build.Output()
	if err != nil {
		t.Fatal(err)
	}
	old, recent, ok := strings.Cut(strings.TrimSpace(string(out)), "\n")
	if !ok {
		t.Fatalf("expected two cached builds, got %q", out)
	}
	age := func(file string, elapsed time.Duration) {
		t.Helper()
		used := time.Now().Add(-elapsed)
		if err := os.Chtimes(file, used, used); err != nil {
			t.Fatal(err)
		}
	}
	trim := func() {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "./scripts/trim-go-cache.sh", cache, "1B")
		cmd.Dir = "../.."
		cmd.Env = env
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("trim Go cache: %v\n%s", err, output)
		}
	}

	age(old, 4*time.Hour)
	age(recent, 150*time.Minute)
	trim()
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected the old build to be evicted, got %v", err)
	}
	if _, err := os.Stat(recent); err != nil {
		t.Fatalf("recent build should survive an over-budget trim: %v", err)
	}

	age(recent, 4*time.Hour)
	trim()
	if _, err := os.Stat(recent); err != nil {
		t.Fatalf("second invocation trimmed again within an hour: %v", err)
	}
}
