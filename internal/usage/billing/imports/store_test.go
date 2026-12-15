package imports

import "testing"

func TestBackoffClampsNonPositiveFailureCounts(t *testing.T) {
	t.Parallel()
	for _, failures := range []int{-5, 0, 1} {
		if got := backoff(failures); got != baseBackoff {
			t.Errorf("backoff(%d) = %v, want %v", failures, got, baseBackoff)
		}
	}
}
