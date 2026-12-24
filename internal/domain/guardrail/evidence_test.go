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

func TestEvidenceAccumulatorMatchesMergeEvidence(t *testing.T) {
	t.Parallel()

	var empty EvidenceAccumulator
	if got := empty.Decisions(); got != nil {
		t.Fatalf("empty accumulator returned %+v, want nil", got)
	}

	batches := [][]Evidence{
		{
			{GuardrailID: "g1", Revision: "r1", Phase: OutputStream, Action: Block, Outcome: Passed, LatencyMS: 2},
			{GuardrailID: "g2", Revision: "r1", Phase: OutputStream, Action: Redact, Outcome: Redacted, Categories: []string{"b", "a", "b"}, LatencyMS: 9},
			{GuardrailID: "g3", Revision: "r1", Phase: OutputStream, Action: Annotate, Outcome: Annotated, Categories: []string{"cat<>&\""}, LatencyMS: 1},
		},
		{
			{GuardrailID: "g1", Revision: "r1", Phase: OutputStream, Action: Block, Outcome: Passed, LatencyMS: 998},
			{GuardrailID: "g2", Revision: "r1", Phase: OutputStream, Action: Redact, Outcome: Redacted, Categories: []string{"c", "a"}, LatencyMS: 91},
			{GuardrailID: "g3", Revision: "r1", Phase: OutputStream, Action: Annotate, Outcome: Annotated, LatencyMS: 99},
		},
		{
			{GuardrailID: "g1", Revision: "r1", Phase: OutputStream, Action: Block, Outcome: Blocked, Categories: []string{"keyword.match"}, LatencyMS: 5},
			{GuardrailID: "g2", Revision: "r1", Phase: OutputStream, Action: Redact, Outcome: Redacted, LatencyMS: 1000},
		},
	}

	var acc EvidenceAccumulator
	var oracle []Evidence
	for _, batch := range batches {
		acc.AddAll(batch)
		oracle = MergeEvidence(oracle, batch)
	}
	got := acc.Decisions()
	if len(got) != len(oracle) {
		t.Fatalf("record count = %d, want %d", len(got), len(oracle))
	}
	for i := range oracle {
		if got[i].GuardrailID != oracle[i].GuardrailID ||
			got[i].Revision != oracle[i].Revision ||
			got[i].Phase != oracle[i].Phase ||
			got[i].Action != oracle[i].Action ||
			got[i].Outcome != oracle[i].Outcome ||
			got[i].LatencyMS != oracle[i].LatencyMS ||
			!slices.Equal(got[i].Categories, oracle[i].Categories) {
			t.Fatalf("record[%d] = %+v, want %+v", i, got[i], oracle[i])
		}
	}

	// Mutating the returned copy must not affect accumulator state.
	got[1].LatencyMS = -1
	got[1].Categories[0] = "mutated"
	again := acc.Decisions()
	if again[1].LatencyMS != oracle[1].LatencyMS || !slices.Equal(again[1].Categories, oracle[1].Categories) {
		t.Fatalf("Decisions() did not return an independent defensive copy: %+v vs %+v", again[1], oracle[1])
	}

	// maxCategories bound must match MergeEvidence.
	manyCats := make([]string, maxCategories)
	for i := range manyCats {
		manyCats[i] = "c" + strconv.Itoa(i)
	}
	var catAcc EvidenceAccumulator
	catBase := Evidence{GuardrailID: "g", Revision: "1", Phase: Output, Action: Block, Outcome: Blocked, Categories: []string{"b"}, LatencyMS: 2}
	catOverflow := Evidence{GuardrailID: "g", Revision: "1", Phase: Output, Action: Block, Outcome: Blocked, Categories: manyCats, LatencyMS: 3}
	catAcc.Add(catBase)
	catAcc.Add(catOverflow)
	catOracle := MergeEvidence([]Evidence{catBase}, []Evidence{catOverflow})
	if err := ValidateEvidence(catAcc.Decisions()); err != nil {
		t.Fatalf("accumulator violated evidence bounds: %v", err)
	}
	if !slices.Equal(catAcc.Decisions()[0].Categories, catOracle[0].Categories) || catAcc.Decisions()[0].LatencyMS != catOracle[0].LatencyMS {
		t.Fatalf("category-limit fold = %+v, want %+v", catAcc.Decisions(), catOracle)
	}

	// maxEvidenceBytes bound must match MergeEvidence.
	wide := []string{strings.Repeat("c", 1024)}
	wideValues := make([]Evidence, MaxEntries*4)
	for i := range wideValues {
		wideValues[i] = Evidence{GuardrailID: strconv.Itoa(i), Revision: "1", Phase: Input, Action: Block, Outcome: Blocked, Categories: wide}
	}
	var byteAcc EvidenceAccumulator
	byteAcc.AddAll(wideValues)
	byteOracle := MergeEvidence(nil, wideValues)
	byteGot := byteAcc.Decisions()
	raw, err := json.Marshal(byteGot)
	if err != nil || len(byteGot) != len(byteOracle) || len(raw) > maxEvidenceBytes {
		t.Fatalf("byte-limit truncation mismatch: got %d records (%d bytes), want %d records", len(byteGot), len(raw), len(byteOracle))
	}

	// MaxEntries*4 bound must match MergeEvidence.
	var countAcc EvidenceAccumulator
	manyEntries := make([]Evidence, MaxEntries*4+10)
	for i := range manyEntries {
		manyEntries[i] = Evidence{GuardrailID: "g" + strconv.Itoa(i), Revision: "1", Phase: OutputStream, Action: Block, Outcome: Passed, LatencyMS: 1}
	}
	countAcc.AddAll(manyEntries)
	countOracle := MergeEvidence(nil, manyEntries)
	if len(countAcc.Decisions()) != MaxEntries*4 || len(countAcc.Decisions()) != len(countOracle) {
		t.Fatalf("entry-count bound = %d, want %d", len(countAcc.Decisions()), len(countOracle))
	}
}
