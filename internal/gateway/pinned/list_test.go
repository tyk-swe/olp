package pinned

import (
	"net/http"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/resources"
)

func TestListedResourcePageBatchAuthorization(t *testing.T) {
	t.Parallel()
	base := time.Unix(1700000000, 0).UTC()
	makeRows := func(n int) []*resources.Resource {
		out := make([]*resources.Resource, n)
		for i := range n {
			out[i] = &resources.Resource{
				ID:        "res_" + string(rune('a'+i%26)) + "_" + time.Duration(i).String(),
				CreatedAt: base.Add(-time.Duration(i) * time.Second),
			}
		}
		return out
	}

	t.Run("authorizes each scan chunk in one batch and skips 404/409", func(t *testing.T) {
		t.Parallel()
		all := makeRows(15)
		var fetchCalls, authCalls int
		fetch := func(anchor resources.ListCursor, count int) ([]*resources.Resource, *fault.Error) {
			fetchCalls++
			start := 0
			if anchor.ID != "" {
				for i, r := range all {
					if r.ID == anchor.ID {
						start = i + 1
						break
					}
				}
			}
			end := min(start+count, len(all))
			return all[start:end], nil
		}
		authorize := func(chunk []*resources.Resource) ([]*fault.Error, *fault.Error) {
			authCalls++
			errs := make([]*fault.Error, len(chunk))
			for i := range chunk {
				switch i % 3 {
				case 1:
					errs[i] = fault.NotFoundError("not_found", "hidden")
				case 2:
					errs[i] = PinUnavailable()
				}
			}
			return errs, nil
		}

		page, next, err := listedResourcePage(4, resources.ListCursor{}, fetch, authorize)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if fetchCalls != 1 || authCalls != 1 {
			t.Fatalf("got fetchCalls=%d authCalls=%d, want 1 and 1", fetchCalls, authCalls)
		}
		if len(page) != 4 {
			t.Fatalf("got %d rows, want 4", len(page))
		}
		if next.ID != page[3].ID {
			t.Fatalf("got next cursor %q, want %q", next.ID, page[3].ID)
		}
	})

	t.Run("aborts immediately on non-404/409 row error or batch error", func(t *testing.T) {
		t.Parallel()
		all := makeRows(5)
		fetch := func(_ resources.ListCursor, count int) ([]*resources.Resource, *fault.Error) {
			return all[:min(count, len(all))], nil
		}
		_, _, err := listedResourcePage(5, resources.ListCursor{}, fetch, func(chunk []*resources.Resource) ([]*fault.Error, *fault.Error) {
			errs := make([]*fault.Error, len(chunk))
			errs[2] = fault.ServerError(http.StatusInternalServerError, "internal_error", "boom")
			return errs, nil
		})
		if err == nil || err.Status != http.StatusInternalServerError {
			t.Fatalf("got %v, want 500 error", err)
		}

		_, _, batchErr := listedResourcePage(5, resources.ListCursor{}, fetch, func(_ []*resources.Resource) ([]*fault.Error, *fault.Error) {
			return nil, fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "down")
		})
		if batchErr == nil || batchErr.Status != http.StatusServiceUnavailable {
			t.Fatalf("got %v, want 503 batch error", batchErr)
		}
	})
}
