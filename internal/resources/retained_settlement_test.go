package resources

import (
	"errors"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/usage"
)

func int64Ptr(v int64) *int64    { return &v }
func stringPtr(v string) *string { return &v }

func TestRetainedObservationDigestDeterminism(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Minute)
	t2 := t0.Add(2 * time.Minute)

	t.Run("same start different end hashes identically regardless of line order", func(t *testing.T) {
		t.Parallel()
		lineShort := RetainedEvidenceLine{
			Component: "storage",
			Model:     "model:v1",
			Start:     t0,
			End:       t1,
			Usage:     usage.AttemptUsage{UsageQuantities: usage.UsageQuantities{StorageByteSeconds: stringPtr("0010.50")}},
		}
		lineLong := RetainedEvidenceLine{
			Component: "storage",
			Model:     "model:v1",
			Start:     t0,
			End:       t2,
			Usage:     usage.AttemptUsage{UsageQuantities: usage.UsageQuantities{StorageByteSeconds: stringPtr("20")}},
		}
		d1, err := retainedObservationDigest(RetainedObservation{
			Lines:      []RetainedEvidenceLine{lineShort, lineLong},
			ObservedAt: t1,
		})
		if err != nil {
			t.Fatalf("digest 1 failed: %v", err)
		}
		d2, err := retainedObservationDigest(RetainedObservation{
			Lines:      []RetainedEvidenceLine{lineLong, lineShort},
			ObservedAt: t2,
		})
		if err != nil {
			t.Fatalf("digest 2 failed: %v", err)
		}
		if d1 != d2 {
			t.Fatalf("digest depended on input order or ObservedAt: %s vs %s", d1, d2)
		}
	})

	t.Run("colon in model name does not cause sort delimiter collision", func(t *testing.T) {
		t.Parallel()
		a := RetainedEvidenceLine{Component: "container", Model: "m", MemoryTier: "4g", Start: t0, End: t1}
		b := RetainedEvidenceLine{Component: "container", Model: "m:4g", MemoryTier: "", Start: t0, End: t1}
		if compareEvidenceLines(a, b) >= 0 || compareEvidenceLines(b, a) <= 0 {
			t.Fatalf("expected strict antisymmetric ordering between %+v and %+v", a, b)
		}
	})

	t.Run("equivalent unnormalized quantities produce identical digest", func(t *testing.T) {
		t.Parallel()
		d1, err := retainedObservationDigest(RetainedObservation{
			Lines: []RetainedEvidenceLine{{
				Component: "storage", Model: "m", Start: t0, End: t1,
				Usage: usage.AttemptUsage{UsageQuantities: usage.UsageQuantities{StorageByteSeconds: stringPtr("001.2500")}},
			}},
		})
		if err != nil {
			t.Fatalf("digest 1: %v", err)
		}
		d2, err := retainedObservationDigest(RetainedObservation{
			Lines: []RetainedEvidenceLine{{
				Component: "storage", Model: "m", Start: t0, End: t1,
				Usage: usage.AttemptUsage{UsageQuantities: usage.UsageQuantities{StorageByteSeconds: stringPtr("1.25")}},
			}},
		})
		if err != nil {
			t.Fatalf("digest 2: %v", err)
		}
		if d1 != d2 {
			t.Fatalf("equivalent quantities produced different digests: %s vs %s", d1, d2)
		}
	})
}

func TestNormalizeRetainedEvidenceMatrix(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 5, 1, 10, 0, 0, 123456789, time.UTC)
	end := start.Add(time.Second)
	nonUTC := time.FixedZone("UTC+2", 2*3600)

	validGeneration := usage.AttemptUsage{
		UsageQuantities: usage.UsageQuantities{
			InputTokens:       int64Ptr(100),
			OutputTokens:      int64Ptr(25),
			CachedInputTokens: int64Ptr(10),
			InvocationCount:   int64Ptr(2),
		},
	}

	tests := []struct {
		name    string
		line    RetainedEvidenceLine
		wantErr bool
	}{
		{
			name: "valid training",
			line: RetainedEvidenceLine{
				Component: "training", Model: "m", Start: start, End: end,
				Usage: usage.AttemptUsage{UsageQuantities: usage.UsageQuantities{TrainingTokens: int64Ptr(500)}},
			},
		},
		{
			name: "valid storage",
			line: RetainedEvidenceLine{
				Component: "storage", Model: "m", Start: start, End: end,
				Usage: usage.AttemptUsage{UsageQuantities: usage.UsageQuantities{StorageByteSeconds: stringPtr("42.5")}},
			},
		},
		{
			name: "valid cache_storage",
			line: RetainedEvidenceLine{
				Component: "cache_storage", Model: "m", Start: start, End: end,
				Usage: usage.AttemptUsage{UsageQuantities: usage.UsageQuantities{CacheTokenSeconds: stringPtr("0")}},
			},
		},
		{
			name: "valid container",
			line: RetainedEvidenceLine{
				Component: "container", Model: "m", MemoryTier: "4g", Start: start, End: end,
				Usage: usage.AttemptUsage{UsageQuantities: usage.UsageQuantities{ContainerSessions: map[string]int64{"4g": 1}}},
			},
		},
		{
			name: "valid generation",
			line: RetainedEvidenceLine{
				Component: "generation", Model: "m", Start: start, End: end,
				Usage: validGeneration,
			},
		},
		{
			name: "rejects non-UTC timestamp",
			line: RetainedEvidenceLine{
				Component: "training", Model: "m", Start: start.In(nonUTC), End: end.In(nonUTC),
				Usage: usage.AttemptUsage{UsageQuantities: usage.UsageQuantities{TrainingTokens: int64Ptr(10)}},
			},
			wantErr: true,
		},
		{
			name: "rejects sub-microsecond interval collapsing after truncation",
			line: RetainedEvidenceLine{
				Component: "training", Model: "m",
				Start: time.Date(2026, 5, 1, 10, 0, 0, 100, time.UTC),
				End:   time.Date(2026, 5, 1, 10, 0, 0, 900, time.UTC),
				Usage: usage.AttemptUsage{UsageQuantities: usage.UsageQuantities{TrainingTokens: int64Ptr(10)}},
			},
			wantErr: true,
		},
		{
			name: "rejects cross-component contamination",
			line: RetainedEvidenceLine{
				Component: "training", Model: "m", Start: start, End: end,
				Usage: usage.AttemptUsage{UsageQuantities: usage.UsageQuantities{
					TrainingTokens:     int64Ptr(10),
					StorageByteSeconds: stringPtr("5"),
				}},
			},
			wantErr: true,
		},
		{
			name: "rejects negative training tokens",
			line: RetainedEvidenceLine{
				Component: "training", Model: "m", Start: start, End: end,
				Usage: usage.AttemptUsage{UsageQuantities: usage.UsageQuantities{TrainingTokens: int64Ptr(-1)}},
			},
			wantErr: true,
		},
		{
			name: "rejects scientific notation quantity",
			line: RetainedEvidenceLine{
				Component: "storage", Model: "m", Start: start, End: end,
				Usage: usage.AttemptUsage{UsageQuantities: usage.UsageQuantities{StorageByteSeconds: stringPtr("1e5")}},
			},
			wantErr: true,
		},
		{
			name: "rejects memory tier on non-container component",
			line: RetainedEvidenceLine{
				Component: "storage", Model: "m", MemoryTier: "1g", Start: start, End: end,
				Usage: usage.AttemptUsage{UsageQuantities: usage.UsageQuantities{StorageByteSeconds: stringPtr("1")}},
			},
			wantErr: true,
		},
		{
			name: "rejects container tier mismatch",
			line: RetainedEvidenceLine{
				Component: "container", Model: "m", MemoryTier: "4g", Start: start, End: end,
				Usage: usage.AttemptUsage{UsageQuantities: usage.UsageQuantities{ContainerSessions: map[string]int64{"1g": 1}}},
			},
			wantErr: true,
		},
		{
			name: "rejects batch flag",
			line: RetainedEvidenceLine{
				Component: "generation", Model: "m", Start: start, End: end,
				Usage: usage.AttemptUsage{UsageQuantities: usage.UsageQuantities{
					InputTokens: int64Ptr(10), OutputTokens: int64Ptr(5), CachedInputTokens: int64Ptr(0), InvocationCount: int64Ptr(1), Batch: true,
				}},
			},
			wantErr: true,
		},
		{
			name: "rejects cached tokens exceeding input tokens",
			line: RetainedEvidenceLine{
				Component: "generation", Model: "m", Start: start, End: end,
				Usage: usage.AttemptUsage{UsageQuantities: usage.UsageQuantities{
					InputTokens: int64Ptr(10), OutputTokens: int64Ptr(5), CachedInputTokens: int64Ptr(11), InvocationCount: int64Ptr(1),
				}},
			},
			wantErr: true,
		},
		{
			name: "rejects unknown component",
			line: RetainedEvidenceLine{
				Component: "unknown", Model: "m", Start: start, End: end,
				Usage: usage.AttemptUsage{UsageQuantities: usage.UsageQuantities{TrainingTokens: int64Ptr(1)}},
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out, err := normalizeRetainedEvidence(tc.line)
			if tc.wantErr {
				if !errors.Is(err, ErrContract) {
					t.Fatalf("got err=%v, want ErrContract", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if out.Usage.Evidence != usage.EvidenceObservedComplete || !out.Usage.Deferred {
				t.Fatalf("expected observed complete deferred usage, got %+v", out.Usage)
			}
			if !out.Start.Equal(tc.line.Start.UTC().Truncate(time.Microsecond)) {
				t.Fatalf("start not microsecond-truncated: got %v", out.Start)
			}
		})
	}
}
