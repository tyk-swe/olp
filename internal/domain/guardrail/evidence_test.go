package guardrail

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestMergeEvidenceFoldsRepeatsWithinLimits(t *testing.T) {
	first := []Evidence{{GuardrailID: "g", Revision: "1", Phase: Output, Action: Block, Outcome: Blocked, Categories: []string{"b"}, LatencyMS: 2}}
	merged := MergeEvidence(first, []Evidence{{GuardrailID: "g", Revision: "1", Phase: Output, Action: Block, Outcome: Blocked, Categories: []string{"a", "b"}, LatencyMS: 3}})
	if len(merged) != 1 || merged[0].LatencyMS != 5 || !slices.Equal(merged[0].Categories, []string{"a", "b"}) || first[0].LatencyMS != 2 {
		t.Fatalf("repeated evaluations were not folded into one record: %+v (input %+v)", merged, first)
	}
	categories := func(prefix string) []string {
		values := make([]string, maxCategories)
		for i := range values {
			values[i] = prefix + strconv.Itoa(i)
		}
		return values
	}
	repeated := MergeEvidence(first, []Evidence{{GuardrailID: "g", Revision: "1", Phase: Output, Action: Block, Outcome: Blocked, Categories: categories("c")}})
	if err := ValidateEvidence(repeated); err != nil {
		t.Fatalf("folding repeats produced evidence usage would drop: %v", err)
	}
	wide := []string{strings.Repeat("c", 1024)}
	values := make([]Evidence, MaxEntries*4)
	for i := range values {
		values[i] = Evidence{GuardrailID: strconv.Itoa(i), Revision: "1", Phase: Input, Action: Block, Outcome: Blocked, Categories: wide}
	}
	bounded := MergeEvidence(nil, values)
	raw, err := json.Marshal(bounded)
	if err != nil || len(bounded) == 0 || len(bounded) == len(values) || len(raw) > maxEvidenceBytes {
		t.Fatalf("evidence escaped the byte limit: %d records, %d bytes", len(bounded), len(raw))
	}
}

func TestModerationCategoryPaths(t *testing.T) {
	t.Parallel()
	for _, category := range []string{"self-harm/intent", "harassment/threatening", "sexual/minors"} {
		if !ValidCategory(category) {
			t.Errorf("rejected category %q", category)
		}
	}
}

func TestEvidenceSizeMatchesJSONMarshal(t *testing.T) {
	t.Parallel()
	cases := []Evidence{
		{GuardrailID: "g", Revision: "r1", Phase: Input, Action: Block, Outcome: Passed, LatencyMS: 0},
		{GuardrailID: "g-1:2/3.4_5", Revision: "rev", Phase: OutputStream, Action: Redact, Outcome: Redacted, Categories: []string{"pii.email", "keyword.match"}, LatencyMS: 987654321},
		{GuardrailID: "g", Revision: "r", Phase: Output, Action: Annotate, Outcome: Annotated, Categories: []string{"cat<>&\""}, LatencyMS: -42},
	}
	for _, tc := range cases {
		raw, err := json.Marshal(tc)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := evidenceSize(tc), len(raw)+1; got != want {
			t.Errorf("evidenceSize(%+v) = %d, want %d (json=%s)", tc, got, want, raw)
		}
	}
}

func TestIdentifierAndCategoryBounds(t *testing.T) {
	t.Parallel()
	if ValidIdentifier("") || ValidIdentifier("-bad") || ValidIdentifier(strings.Repeat("a", 129)) || ValidIdentifier("ok\x80") {
		t.Fatal("accepted invalid identifier")
	}
	if !ValidIdentifier("a:b/c.d_e-0") || !ValidIdentifier(strings.Repeat("a", 128)) {
		t.Fatal("rejected valid identifier")
	}
	if ValidCategory("a:b") || ValidCategory("") || ValidCategory(strings.Repeat("a", 129)) {
		t.Fatal("accepted invalid category")
	}
	if !ValidCategory("a/b.c_d-0") || !ValidCategory(strings.Repeat("a", 128)) {
		t.Fatal("rejected valid category")
	}
}
