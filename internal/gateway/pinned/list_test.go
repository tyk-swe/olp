package pinned

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/resources"
)

func TestListedResourcePageSkipsStaleRowsAndRefills(t *testing.T) {
	t.Parallel()
	all := []*resources.Resource{
		{ID: "stale-1"}, {ID: "hidden-1"}, {ID: "valid-1"}, {ID: "valid-2"}, {ID: "stale-2"}, {ID: "valid-3"},
	}
	fetchFrom := func(rows []*resources.Resource) func(resources.ListCursor, int) ([]*resources.Resource, *fault.Error) {
		return func(cursor resources.ListCursor, count int) ([]*resources.Resource, *fault.Error) {
			start := 0
			if cursor.ID != "" {
				start = len(rows)
				for i, row := range rows {
					if row.ID == cursor.ID {
						start = i + 1
						break
					}
				}
			}
			if start >= len(rows) {
				return nil, nil
			}
			return rows[start:min(start+count, len(rows))], nil
		}
	}
	authorize := func(row *resources.Resource) *fault.Error {
		switch {
		case strings.HasPrefix(row.ID, "stale"):
			return kernel.PinUnavailable()
		case strings.HasPrefix(row.ID, "hidden"):
			return fault.NotFoundError("not_found", "No resource with this identifier exists for this key.")
		case row.ID == "broken-1":
			return fault.ServerError(http.StatusInternalServerError, "internal_error", "The stored target could not be rebuilt.")
		}
		return nil
	}
	ids := func(page []*resources.Resource) []string {
		got := make([]string, len(page))
		for i, row := range page {
			got[i] = row.ID
		}
		return got
	}

	page, continuation, err := listedResourcePage(10, resources.ListCursor{}, fetchFrom(all), authorize)
	if err != nil {
		t.Fatalf("mixed page error: %v", err)
	}
	if continuation.ID != "" || !slices.Equal(ids(page), []string{"valid-1", "valid-2", "valid-3"}) {
		t.Fatalf("mixed page = %v continuation=%q, want only the valid rows and no continuation", ids(page), continuation.ID)
	}

	page, continuation, err = listedResourcePage(2, resources.ListCursor{}, fetchFrom(all), authorize)
	if err != nil {
		t.Fatalf("refilled page error: %v", err)
	}
	if continuation.ID != "valid-2" || !slices.Equal(ids(page), []string{"valid-1", "valid-2"}) {
		t.Fatalf("refilled page = %v continuation=%q, want [valid-1 valid-2] with a continuation", ids(page), continuation.ID)
	}
	page, continuation, err = listedResourcePage(2, continuation, fetchFrom(all), authorize)
	if err != nil {
		t.Fatalf("following page error: %v", err)
	}
	if continuation.ID != "" || !slices.Equal(ids(page), []string{"valid-3"}) {
		t.Fatalf("following page = %v continuation=%q, want [valid-3] and no continuation", ids(page), continuation.ID)
	}

	staleOnly := []*resources.Resource{{ID: "stale-1"}, {ID: "stale-2"}, {ID: "stale-3"}}
	page, continuation, err = listedResourcePage(2, resources.ListCursor{}, fetchFrom(staleOnly), authorize)
	if err != nil {
		t.Fatalf("all-stale page error: %v", err)
	}
	if continuation.ID != "" || len(page) != 0 {
		t.Fatalf("all-stale page = %v continuation=%q, want empty with no continuation", ids(page), continuation.ID)
	}

	broken := []*resources.Resource{{ID: "valid-1"}, {ID: "broken-1"}}
	if _, _, err := listedResourcePage(2, resources.ListCursor{}, fetchFrom(broken), authorize); err == nil || err.Status != http.StatusInternalServerError {
		t.Fatalf("broken row error = %v, want the request to fail with 500", err)
	}
	fetchErr := fault.ServerError(http.StatusInternalServerError, "internal_error", "The resource list could not be read.")
	failingFetch := func(resources.ListCursor, int) ([]*resources.Resource, *fault.Error) { return nil, fetchErr }
	if _, _, err := listedResourcePage(2, resources.ListCursor{}, failingFetch, authorize); err != fetchErr {
		t.Fatalf("fetch error = %v, want %v", err, fetchErr)
	}

	t.Run("bounded scan can continue without exposing denied IDs", func(t *testing.T) {
		denied := make([]*resources.Resource, 500)
		for i := range denied {
			denied[i] = &resources.Resource{ID: fmt.Sprintf("stale-%d", i)}
		}
		fetch := fetchFrom(append(denied, &resources.Resource{ID: "valid-1"}))
		server := New(nil, kernel.Dependencies{Digester: secrets.NewAuthKey(make([]byte, 32), "test-installation")})
		page, cursor, err := server.ListedResourcePage("key-a", "pageToken", 2, "", fetch, authorize)
		if err != nil || len(page) != 0 || cursor == "" || strings.Contains(cursor, "stale-") {
			t.Fatalf("first page = %v cursor=%q err=%v, want empty page with an opaque continuation", ids(page), cursor, err)
		}
		if _, _, err := server.ListedResourcePage("key-b", "pageToken", 2, cursor, fetch, authorize); err == nil || err.Status != http.StatusBadRequest {
			t.Fatalf("another key's continuation error = %v, want 400", err)
		}
		page, cursor, err = server.ListedResourcePage("key-a", "pageToken", 2, cursor, fetch, authorize)
		if err != nil || cursor != "" || !slices.Equal(ids(page), []string{"valid-1"}) {
			t.Fatalf("next page = %v cursor=%q err=%v, want visible row and no continuation", ids(page), cursor, err)
		}
	})
}
