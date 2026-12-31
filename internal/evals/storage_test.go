package evals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

type fakeRow struct {
	scanFn func(dest ...any) error
}

func (r fakeRow) Scan(dest ...any) error {
	return r.scanFn(dest...)
}

type recordedExec struct {
	sql  string
	args []any
}

type fakeDatasetTx struct {
	pgx.Tx
	datasetMissing bool
	lockErr        error
	existingCount  int
	countErr       error
	execErr        error
	queryRows      []string
	execs          []recordedExec
	execCount      int
	recordExecs    bool
}

func newFakeDatasetTx(existing int) *fakeDatasetTx {
	return &fakeDatasetTx{
		existingCount: existing,
		recordExecs:   true,
	}
}

func (f *fakeDatasetTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	if f.recordExecs {
		f.queryRows = append(f.queryRows, sql)
	}
	switch {
	case strings.Contains(sql, "FOR UPDATE"):
		return fakeRow{scanFn: func(dest ...any) error {
			if f.lockErr != nil {
				return f.lockErr
			}
			if f.datasetMissing {
				return pgx.ErrNoRows
			}
			if len(args) > 0 {
				if id, ok := args[0].(string); ok {
					*(dest[0].(*string)) = id
				}
			}
			return nil
		}}
	case strings.Contains(sql, "count(*)"):
		return fakeRow{scanFn: func(dest ...any) error {
			if f.countErr != nil {
				return f.countErr
			}
			*(dest[0].(*int)) = f.existingCount
			return nil
		}}
	default:
		return fakeRow{scanFn: func(...any) error {
			return fmt.Errorf("unexpected QueryRow SQL: %s", sql)
		}}
	}
}

func (f *fakeDatasetTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	f.execCount++
	if f.recordExecs {
		f.execs = append(f.execs, recordedExec{sql: sql, args: args})
	}
	if f.execErr != nil {
		return pgconn.CommandTag{}, f.execErr
	}
	return pgconn.CommandTag{}, nil
}

func TestCreateDatasetItemsBulk(t *testing.T) {
	t.Parallel()

	t.Run("inserts 2 items in one unnest statement with aligned column arrays", func(t *testing.T) {
		t.Parallel()
		tx := newFakeDatasetTx(3)
		datasetID := ids.New()
		items := []DatasetItemWrite{
			{
				Input:          "hello",
				Variables:      map[string]json.RawMessage{"lang": json.RawMessage(`"en"`)},
				ExpectedOutput: "world",
				Metadata:       map[string]any{"source": "csv", "row": 1},
			},
			{
				Input:          "second",
				ExpectedOutput: "output-2",
			},
		}

		created, total, err := CreateDatasetItemsBulk(t.Context(), tx, datasetID, items)
		if err != nil {
			t.Fatalf("CreateDatasetItemsBulk error: %v", err)
		}
		if total != 5 {
			t.Fatalf("total = %d, want 5", total)
		}
		if len(created) != 2 {
			t.Fatalf("len(created) = %d, want 2", len(created))
		}
		if len(tx.execs) != 1 {
			t.Fatalf("expected 1 Exec call, got %d", len(tx.execs))
		}

		call := tx.execs[0]
		if !strings.Contains(call.sql, "INSERT INTO olp.eval_dataset_items") || !strings.Contains(call.sql, "unnest(") {
			t.Fatalf("unexpected SQL: %s", call.sql)
		}
		if len(call.args) != 7 {
			t.Fatalf("expected 7 args, got %d", len(call.args))
		}

		if gotDatasetID := call.args[0].(string); gotDatasetID != datasetID {
			t.Fatalf("datasetID arg = %q, want %q", gotDatasetID, datasetID)
		}
		itemIDs := call.args[1].([]string)
		inputs := call.args[2].([]string)
		varsJSONs := call.args[3].([][]byte)
		expectedOutputs := call.args[4].([]string)
		metaJSONs := call.args[5].([][]byte)
		batchNow := call.args[6].(time.Time)

		if len(itemIDs) != 2 || itemIDs[0] != created[0].ID || itemIDs[1] != created[1].ID {
			t.Fatalf("itemIDs = %v, want [%s %s]", itemIDs, created[0].ID, created[1].ID)
		}
		if !(itemIDs[0] < itemIDs[1]) {
			t.Fatalf("expected strictly ascending UUIDv7 IDs, got %q >= %q", itemIDs[0], itemIDs[1])
		}
		if !slices.Equal(inputs, []string{"hello", "second"}) {
			t.Fatalf("inputs = %v, want [hello second]", inputs)
		}
		if !slices.Equal(expectedOutputs, []string{"world", "output-2"}) {
			t.Fatalf("expectedOutputs = %v, want [world output-2]", expectedOutputs)
		}
		if string(varsJSONs[0]) != `{"lang":"en"}` || string(varsJSONs[1]) != `{}` {
			t.Fatalf("varsJSONs = [%s %s], want [{\"lang\":\"en\"} {}]", varsJSONs[0], varsJSONs[1])
		}
		if !strings.Contains(string(metaJSONs[0]), `"source":"csv"`) || string(metaJSONs[1]) != `{}` {
			t.Fatalf("metaJSONs = [%s %s]", metaJSONs[0], metaJSONs[1])
		}
		if batchNow.Location() != time.UTC {
			t.Fatalf("batchNow location = %v, want UTC", batchNow.Location())
		}
		for i, item := range created {
			if item.DatasetID != datasetID {
				t.Fatalf("created[%d].DatasetID = %q, want %q", i, item.DatasetID, datasetID)
			}
			if !item.CreatedAt.Equal(batchNow) || !item.UpdatedAt.Equal(batchNow) {
				t.Fatalf("created[%d] timestamps (%v, %v) != batchNow %v", i, item.CreatedAt, item.UpdatedAt, batchNow)
			}
			if item.Variables == nil || item.Metadata == nil {
				t.Fatalf("created[%d] nil map: vars=%v meta=%v", i, item.Variables, item.Metadata)
			}
		}
	})

	t.Run("inserts HardMaxItems (500) in one unnest statement", func(t *testing.T) {
		t.Parallel()
		tx := newFakeDatasetTx(0)
		datasetID := ids.New()
		items := make([]DatasetItemWrite, HardMaxItems)
		for i := range items {
			items[i] = DatasetItemWrite{
				Input:          fmt.Sprintf("input-%d", i),
				ExpectedOutput: fmt.Sprintf("expected-%d", i),
				Metadata:       map[string]any{"index": i},
			}
		}

		created, total, err := CreateDatasetItemsBulk(t.Context(), tx, datasetID, items)
		if err != nil {
			t.Fatalf("CreateDatasetItemsBulk(500) error: %v", err)
		}
		if total != HardMaxItems || len(created) != HardMaxItems {
			t.Fatalf("got total=%d len(created)=%d, want %d", total, len(created), HardMaxItems)
		}
		if len(tx.execs) != 1 {
			t.Fatalf("expected 1 Exec call for %d items, got %d", HardMaxItems, len(tx.execs))
		}

		call := tx.execs[0]
		itemIDs := call.args[1].([]string)
		inputs := call.args[2].([]string)
		varsJSONs := call.args[3].([][]byte)
		expectedOutputs := call.args[4].([]string)
		metaJSONs := call.args[5].([][]byte)

		if len(itemIDs) != HardMaxItems || len(inputs) != HardMaxItems || len(varsJSONs) != HardMaxItems || len(expectedOutputs) != HardMaxItems || len(metaJSONs) != HardMaxItems {
			t.Fatalf("column slice length mismatch: ids=%d inputs=%d vars=%d expected=%d meta=%d",
				len(itemIDs), len(inputs), len(varsJSONs), len(expectedOutputs), len(metaJSONs))
		}
		for i := range HardMaxItems {
			if itemIDs[i] != created[i].ID {
				t.Fatalf("itemIDs[%d] = %q, want %q", i, itemIDs[i], created[i].ID)
			}
			if i > 0 && !(itemIDs[i-1] < itemIDs[i]) {
				t.Fatalf("IDs not strictly ascending at %d: %q >= %q", i, itemIDs[i-1], itemIDs[i])
			}
			if inputs[i] != fmt.Sprintf("input-%d", i) || expectedOutputs[i] != fmt.Sprintf("expected-%d", i) {
				t.Fatalf("misaligned input/expected at %d: (%q, %q)", i, inputs[i], expectedOutputs[i])
			}
		}
	})

	t.Run("empty batch skips Exec and returns empty slice", func(t *testing.T) {
		t.Parallel()
		for _, empty := range [][]DatasetItemWrite{nil, {}} {
			tx := newFakeDatasetTx(7)
			created, total, err := CreateDatasetItemsBulk(t.Context(), tx, ids.New(), empty)
			if err != nil {
				t.Fatalf("CreateDatasetItemsBulk(empty) error: %v", err)
			}
			if total != 7 {
				t.Fatalf("total = %d, want 7", total)
			}
			if created == nil || len(created) != 0 {
				t.Fatalf("created = %#v, want empty non-nil slice", created)
			}
			if len(tx.execs) != 0 {
				t.Fatalf("expected 0 Exec calls for empty batch, got %d", len(tx.execs))
			}
		}
	})

	t.Run("missing dataset returns 404 without Exec", func(t *testing.T) {
		t.Parallel()
		tx := newFakeDatasetTx(0)
		tx.datasetMissing = true
		_, _, err := CreateDatasetItemsBulk(t.Context(), tx, ids.New(), []DatasetItemWrite{{Input: "a"}})
		prob, ok := errors.AsType[*problem.Problem](err)
		if !ok || prob.Status != http.StatusNotFound || prob.Code != "not_found" {
			t.Fatalf("got err %v, want 404 not_found problem", err)
		}
		if len(tx.execs) != 0 {
			t.Fatalf("expected 0 Exec calls, got %d", len(tx.execs))
		}
	})

	t.Run("rejects batch exceeding HardMaxItems without Exec", func(t *testing.T) {
		t.Parallel()
		tx := newFakeDatasetTx(HardMaxItems - 1)
		_, existing, err := CreateDatasetItemsBulk(t.Context(), tx, ids.New(), []DatasetItemWrite{{Input: "a"}, {Input: "b"}})
		prob, ok := errors.AsType[*problem.Problem](err)
		if !ok || prob.Status != http.StatusUnprocessableEntity || prob.Field != "items" {
			t.Fatalf("got err %v, want 422 problem on field items", err)
		}
		if existing != HardMaxItems-1 {
			t.Fatalf("existing = %d, want %d", existing, HardMaxItems-1)
		}
		if len(tx.execs) != 0 {
			t.Fatalf("expected 0 Exec calls, got %d", len(tx.execs))
		}
	})

	t.Run("invalid variables or metadata fails with zero Exec calls", func(t *testing.T) {
		t.Parallel()

		txVars := newFakeDatasetTx(2)
		_, existing, err := CreateDatasetItemsBulk(t.Context(), txVars, ids.New(), []DatasetItemWrite{
			{Input: "ok"},
			{Input: "bad-vars", Variables: map[string]json.RawMessage{"k": json.RawMessage(`{invalid`)}},
		})
		prob, ok := errors.AsType[*problem.Problem](err)
		if !ok || prob.Status != http.StatusUnprocessableEntity || prob.Field != "variables" {
			t.Fatalf("got err %v, want 422 problem on field variables", err)
		}
		if existing != 2 || len(txVars.execs) != 0 {
			t.Fatalf("got existing=%d execs=%d, want 2 and 0", existing, len(txVars.execs))
		}

		txMeta := newFakeDatasetTx(4)
		_, existing, err = CreateDatasetItemsBulk(t.Context(), txMeta, ids.New(), []DatasetItemWrite{
			{Input: "ok"},
			{Input: "bad-meta", Metadata: map[string]any{"bad": func() {}}},
		})
		prob, ok = errors.AsType[*problem.Problem](err)
		if !ok || prob.Status != http.StatusUnprocessableEntity || prob.Field != "metadata" {
			t.Fatalf("got err %v, want 422 problem on field metadata", err)
		}
		if existing != 4 || len(txMeta.execs) != 0 {
			t.Fatalf("got existing=%d execs=%d, want 4 and 0", existing, len(txMeta.execs))
		}
	})

	t.Run("propagates Exec error", func(t *testing.T) {
		t.Parallel()
		tx := newFakeDatasetTx(1)
		wantErr := errors.New("check constraint violated")
		tx.execErr = wantErr
		created, existing, err := CreateDatasetItemsBulk(t.Context(), tx, ids.New(), []DatasetItemWrite{{Input: "a"}})
		if !errors.Is(err, wantErr) {
			t.Fatalf("got err %v, want %v", err, wantErr)
		}
		if created != nil || existing != 1 {
			t.Fatalf("got created=%v existing=%d, want nil and 1", created, existing)
		}
	})
}

func TestCreateDatasetItem(t *testing.T) {
	t.Parallel()
	tx := newFakeDatasetTx(0)
	datasetID := ids.New()

	item, err := CreateDatasetItem(t.Context(), tx, datasetID, DatasetItemWrite{
		Input:          "single-input",
		ExpectedOutput: "single-output",
	})
	if err != nil {
		t.Fatalf("CreateDatasetItem error: %v", err)
	}
	if len(tx.execs) != 1 {
		t.Fatalf("expected 1 Exec call, got %d", len(tx.execs))
	}
	if item.DatasetID != datasetID || item.Input != "single-input" || item.ExpectedOutput != "single-output" {
		t.Fatalf("unexpected item: %+v", item)
	}
	if !ids.Valid(item.ID) {
		t.Fatalf("invalid item ID: %q", item.ID)
	}
}

func BenchmarkCreateDatasetItemsBulk(b *testing.B) {
	for _, size := range []int{100, 500} {
		b.Run(fmt.Sprintf("items=%d", size), func(b *testing.B) {
			datasetID := ids.New()
			items := make([]DatasetItemWrite, size)
			for i := range items {
				items[i] = DatasetItemWrite{
					Input:          fmt.Sprintf("prompt input %d", i),
					Variables:      map[string]json.RawMessage{"topic": json.RawMessage(`"billing"`)},
					ExpectedOutput: fmt.Sprintf("expected output %d", i),
					Metadata:       map[string]any{"source": "benchmark", "index": i},
				}
			}
			tx := &fakeDatasetTx{}
			ctx := b.Context()
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if _, _, err := CreateDatasetItemsBulk(ctx, tx, datasetID, items); err != nil {
					b.Fatalf("CreateDatasetItemsBulk error: %v", err)
				}
			}
			b.ReportMetric(float64(tx.execCount)/float64(b.N), "execs/op")
		})
	}
}
