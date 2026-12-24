package guardrails

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
)

func TestValidateVerdictSpans(t *testing.T) {
	t.Parallel()

	// "café 🚀 end":
	// 'c'(0) 'a'(1) 'f'(2) 'é'(3..5) ' '(5) '🚀'(6..10) ' '(10) 'e'(11) 'n'(12) 'd'(13)
	multiByte := "café 🚀 end"

	t.Run("accepts valid multibyte and adjacent spans", func(t *testing.T) {
		segments := []Segment{
			{ID: "s1", Text: multiByte},
			{ID: "s2", Text: "alpha beta"},
		}
		v := redacting([]Redaction{
			{Segment: "s1", Start: 6, End: 10, Replacement: "[emoji]"},
			{Segment: "s1", Start: 3, End: 5, Replacement: "e"},
			{Segment: "s1", Start: 5, End: 6, Replacement: "_"},
			{Segment: "s2", Start: 0, End: 5, Replacement: strings.Repeat("x", 4096)},
		}, "pii.email")
		if err := ValidateVerdict(v, segments); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	invalidCases := []struct {
		name       string
		segments   []Segment
		redactions []Redaction
	}{
		{
			name:     "start mid-rune in 2-byte char",
			segments: []Segment{{ID: "s1", Text: multiByte}},
			redactions: []Redaction{
				{Segment: "s1", Start: 4, End: 5, Replacement: "x"},
			},
		},
		{
			name:     "end mid-rune in 4-byte emoji",
			segments: []Segment{{ID: "s1", Text: multiByte}},
			redactions: []Redaction{
				{Segment: "s1", Start: 6, End: 8, Replacement: "x"},
			},
		},
		{
			name:     "invalid UTF-8 before span",
			segments: []Segment{{ID: "s1", Text: "\xffhello world"}},
			redactions: []Redaction{
				{Segment: "s1", Start: 1, End: 6, Replacement: "x"},
			},
		},
		{
			name:     "invalid UTF-8 inside span",
			segments: []Segment{{ID: "s1", Text: "hello\xffworld"}},
			redactions: []Redaction{
				{Segment: "s1", Start: 4, End: 7, Replacement: "x"},
			},
		},
		{
			name:     "invalid UTF-8 after span",
			segments: []Segment{{ID: "s1", Text: "hello world\xff"}},
			redactions: []Redaction{
				{Segment: "s1", Start: 0, End: 5, Replacement: "x"},
			},
		},
		{
			name:     "overlapping spans",
			segments: []Segment{{ID: "s1", Text: "0123456789"}},
			redactions: []Redaction{
				{Segment: "s1", Start: 2, End: 6, Replacement: "a"},
				{Segment: "s1", Start: 5, End: 8, Replacement: "b"},
			},
		},
		{
			name:     "duplicate identical spans",
			segments: []Segment{{ID: "s1", Text: "0123456789"}},
			redactions: []Redaction{
				{Segment: "s1", Start: 2, End: 5, Replacement: "a"},
				{Segment: "s1", Start: 2, End: 5, Replacement: "b"},
			},
		},
		{
			name:     "empty span",
			segments: []Segment{{ID: "s1", Text: "hello"}},
			redactions: []Redaction{
				{Segment: "s1", Start: 2, End: 2, Replacement: "x"},
			},
		},
		{
			name:     "inverted span",
			segments: []Segment{{ID: "s1", Text: "hello"}},
			redactions: []Redaction{
				{Segment: "s1", Start: 4, End: 2, Replacement: "x"},
			},
		},
		{
			name:     "negative start",
			segments: []Segment{{ID: "s1", Text: "hello"}},
			redactions: []Redaction{
				{Segment: "s1", Start: -1, End: 2, Replacement: "x"},
			},
		},
		{
			name:     "end past length",
			segments: []Segment{{ID: "s1", Text: "hello"}},
			redactions: []Redaction{
				{Segment: "s1", Start: 0, End: 6, Replacement: "x"},
			},
		},
		{
			name:     "unknown segment",
			segments: []Segment{{ID: "s1", Text: "hello"}},
			redactions: []Redaction{
				{Segment: "missing", Start: 0, End: 2, Replacement: "x"},
			},
		},
		{
			name:     "replacement exceeds 4096 bytes",
			segments: []Segment{{ID: "s1", Text: "hello"}},
			redactions: []Redaction{
				{Segment: "s1", Start: 0, End: 5, Replacement: strings.Repeat("a", 4097)},
			},
		},
		{
			name:     "invalid UTF-8 replacement",
			segments: []Segment{{ID: "s1", Text: "hello"}},
			redactions: []Redaction{
				{Segment: "s1", Start: 0, End: 5, Replacement: "bad\xff"},
			},
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			v := redacting(tc.redactions, "pii.email")
			if err := ValidateVerdict(v, tc.segments); !errors.Is(err, ErrEvaluation) {
				t.Fatalf("got err=%v, want ErrEvaluation", err)
			}
		})
	}
}

func TestApplyRedactionsMaxContentBytes(t *testing.T) {
	t.Parallel()

	t.Run("rejects growing replacement over MaxContentBytes", func(t *testing.T) {
		seg := Segment{ID: "s1", Text: strings.Repeat("a", MaxContentBytes)}
		edits := []Redaction{{Segment: "s1", Start: 0, End: 1, Replacement: "bb"}}
		if _, err := applyRedactions([]Segment{seg}, edits, guardrail.Redact, nil); !errors.Is(err, ErrEvaluation) {
			t.Fatalf("got err=%v, want ErrEvaluation", err)
		}
	})

	t.Run("accepts exact MaxContentBytes after growing and shrinking", func(t *testing.T) {
		seg := Segment{ID: "s1", Text: strings.Repeat("a", MaxContentBytes)}
		edits := []Redaction{
			{Segment: "s1", Start: 0, End: 10, Replacement: strings.Repeat("b", 20)},
			{Segment: "s1", Start: 100, End: 120, Replacement: strings.Repeat("c", 10)},
		}
		out, err := applyRedactions([]Segment{seg}, edits, guardrail.Redact, nil)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if len(out[0].Text) != MaxContentBytes {
			t.Fatalf("got len=%d, want %d", len(out[0].Text), MaxContentBytes)
		}
	})

	t.Run("rejects shrinking then growing past MaxContentBytes", func(t *testing.T) {
		seg := Segment{ID: "s1", Text: strings.Repeat("a", MaxContentBytes)}
		edits := []Redaction{
			{Segment: "s1", Start: 0, End: 10, Replacement: "x"},
			{Segment: "s1", Start: 100, End: 110, Replacement: strings.Repeat("y", 20)},
		}
		if _, err := applyRedactions([]Segment{seg}, edits, guardrail.Redact, nil); !errors.Is(err, ErrEvaluation) {
			t.Fatalf("got err=%v, want ErrEvaluation", err)
		}
	})
}

func TestApplyRedactionsMaskingRoundTripAndLimits(t *testing.T) {
	t.Parallel()

	segments := []Segment{
		{ID: "s1", Text: "alice@example.com met bob@example.com and alice@example.com"},
		{ID: "s2", Text: "untouched segment"},
		{ID: "s3", Text: "contact bob@example.com"},
	}
	edits := []Redaction{
		{Segment: "s1", Start: 42, End: 59, Replacement: "[REDACTED]"},
		{Segment: "s1", Start: 0, End: 17, Replacement: "[REDACTED]"},
		{Segment: "s1", Start: 22, End: 37, Replacement: "[REDACTED]"},
		{Segment: "s3", Start: 8, End: 23, Replacement: "[REDACTED]"},
	}

	masks := &Masking{}
	out, err := applyRedactions(segments, edits, guardrail.Mask, masks)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if out[1].Text != segments[1].Text {
		t.Fatalf("untouched segment changed: got %q", out[1].Text)
	}
	if strings.Contains(out[0].Text, "alice@example.com") || strings.Contains(out[0].Text, "bob@example.com") {
		t.Fatalf("secrets remained in masked output: %q", out[0].Text)
	}
	// Repeated values reuse the same placeholder across and within segments.
	parts := strings.Split(out[0].Text, " ")
	if len(parts) != 5 || parts[0] != parts[4] || parts[0] == parts[2] {
		t.Fatalf("unexpected placeholder reuse pattern: %q", out[0].Text)
	}
	if !strings.HasSuffix(out[2].Text, parts[2]) {
		t.Fatalf("cross-segment placeholder mismatch: s1=%q s3=%q", out[0].Text, out[2].Text)
	}
	for i, seg := range out {
		if restored := seg.Restore(masks); restored.Text != segments[i].Text {
			t.Fatalf("segment %d restore mismatch: got %q, want %q", i, restored.Text, segments[i].Text)
		}
	}

	t.Run("nil masks returns ErrEvaluation", func(t *testing.T) {
		if _, err := applyRedactions(segments, edits, guardrail.Mask, nil); !errors.Is(err, ErrEvaluation) {
			t.Fatalf("got err=%v, want ErrEvaluation", err)
		}
	})

	t.Run("enforces MaxFindings distinct placeholders", func(t *testing.T) {
		var sb strings.Builder
		var manyEdits []Redaction
		for i := range MaxFindings + 1 {
			start := sb.Len()
			sb.WriteString(fmt.Sprintf("secret-%04d", i))
			end := sb.Len()
			sb.WriteByte(' ')
			manyEdits = append(manyEdits, Redaction{Segment: "big", Start: start, End: end, Replacement: "[REDACTED]"})
		}
		_, err := applyRedactions([]Segment{{ID: "big", Text: sb.String()}}, manyEdits, guardrail.Mask, &Masking{})
		if !errors.Is(err, ErrEvaluation) {
			t.Fatalf("got err=%v, want ErrEvaluation", err)
		}
	})
}

func TestWorkflowRecoveryOriginalsAndIDs(t *testing.T) {
	t.Parallel()

	segments := []Segment{
		{ID: "s0", Text: "zero"},
		{ID: "s1", Text: "one"},
		{ID: "s2", Text: "two"},
		{ID: "s3", Text: "three"},
	}
	redactions := []Redaction{
		{Segment: "s3", Start: 0, End: 5, Replacement: "[c3]"},
		{Segment: "s1", Start: 0, End: 3, Replacement: "[c1]"},
		{Segment: "s3", Start: 0, End: 5, Replacement: "[c3-dup]"},
	}

	if got := recoveryOriginals(segments, redactions, false); got != nil {
		t.Fatalf("retain=false returned %+v, want nil", got)
	}

	originals := recoveryOriginals(segments, redactions, true)
	if len(originals) != 2 || originals[0].ID != "s1" || originals[1].ID != "s3" {
		t.Fatalf("unexpected originals: %+v", originals)
	}

	transformed := []Segment{
		{ID: "s0", Text: "zero"},
		{ID: "s1", Text: "[c1]"},
		{ID: "s2", Text: "two"},
		{ID: "s3", Text: "[c3]"},
	}
	withIDs := appendRecoveryIDs(transformed, originals, 5)
	want := []string{
		"zero",
		"[c1]\n[recovery id: 5]",
		"two",
		"[c3]\n[recovery id: 6]",
	}
	for i, w := range want {
		if withIDs[i].Text != w {
			t.Errorf("segment %d: got %q, want %q", i, withIDs[i].Text, w)
		}
	}
}

func makeDenseRedactionFixture(segCount, segBytes, totalFindings int) ([]Segment, []Redaction) {
	segments := make([]Segment, segCount)
	perSeg := totalFindings / segCount
	redactions := make([]Redaction, 0, totalFindings)
	const token = "SECRET1234"
	for s := range segCount {
		id := fmt.Sprintf("seg-%03d", s)
		stride := max(segBytes/perSeg, len(token)+1)
		var sb strings.Builder
		sb.Grow(segBytes)
		for range perSeg {
			start := sb.Len()
			sb.WriteString(token)
			end := sb.Len()
			redactions = append(redactions, Redaction{
				Segment:     id,
				Start:       start,
				End:         end,
				Replacement: "[REDACTED]",
			})
			pad := stride - len(token)
			if pad > 0 {
				sb.WriteString(strings.Repeat("a", pad))
			}
		}
		if sb.Len() < segBytes {
			sb.WriteString(strings.Repeat("b", segBytes-sb.Len()))
		}
		segments[s] = Segment{ID: id, Text: sb.String()}
	}
	return segments, redactions
}

func BenchmarkValidateVerdict(b *testing.B) {
	cases := []struct {
		name          string
		segCount      int
		segBytes      int
		totalFindings int
	}{
		{"256KiB_500findings", 1, 256 << 10, 500},
		{"1MiB_2000findings", 1, 1 << 20, 2000},
		{"200segments_4KiB_2000findings", 200, 4 << 10, 2000},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			segments, redactions := makeDenseRedactionFixture(tc.segCount, tc.segBytes, tc.totalFindings)
			v := redacting(redactions, "pii.email")
			b.ReportAllocs()
			b.SetBytes(int64(tc.segCount * tc.segBytes))
			for b.Loop() {
				if err := ValidateVerdict(v, segments); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkApplyRedactions(b *testing.B) {
	cases := []struct {
		name          string
		segCount      int
		segBytes      int
		totalFindings int
	}{
		{"256KiB_500findings", 1, 256 << 10, 500},
		{"1MiB_2000findings", 1, 1 << 20, 2000},
		{"200segments_4KiB_2000findings", 200, 4 << 10, 2000},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			segments, redactions := makeDenseRedactionFixture(tc.segCount, tc.segBytes, tc.totalFindings)
			b.ReportAllocs()
			b.SetBytes(int64(tc.segCount * tc.segBytes))
			for b.Loop() {
				if _, err := applyRedactions(segments, redactions, guardrail.Redact, nil); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkRecovery(b *testing.B) {
	segments, redactions := makeDenseRedactionFixture(200, 4<<10, 2000)
	b.ReportAllocs()
	for b.Loop() {
		originals := recoveryOriginals(segments, redactions, true)
		_ = appendRecoveryIDs(segments, originals, 0)
	}
}
