package cloak

import (
	"testing"
)

func TestClaudeComputeBuildHashUTF16Sampling(t *testing.T) {
	t.Parallel()

	short := computeClaudeBuildHash("abc", "2.1.321")
	if len(short) != 3 {
		t.Fatalf("build hash length = %d, want 3", len(short))
	}
	same := computeClaudeBuildHash("abc", "2.1.321")
	if short != same {
		t.Fatalf("build hash not deterministic: %q vs %q", short, same)
	}
	longA := computeClaudeBuildHash("0123A56B890123456789C", "2.1.321")
	longB := computeClaudeBuildHash("xxxxAxxBxxxxxxxxxxxxC", "2.1.321")
	if longA != longB {
		t.Fatalf("UTF-16 sampling at indices 4,7,20 should match: %q vs %q", longA, longB)
	}
}
