package upstream

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/tyk-swe/olp/internal/resources/batches"
)

func TestPageByteBoundary(t *testing.T) {
	t.Parallel()

	const body = "first\r\nsecond"
	for _, limit := range []int64{int64(len(body)), int64(len(body) - 1)} {
		var ids []string
		cursor, n, digest, err := readPages(bytes.NewBufferString(body), batches.Cursor{}, "file", batches.PhaseOutput, func(line []byte, num int64) (batches.Result, error) {
			return batches.Result{CustomID: fmt.Sprintf("%d:%s", num, line)}, nil
		}, func(page []batches.Result, _ batches.Cursor) error {
			for _, r := range page {
				ids = append(ids, r.CustomID)
			}
			return nil
		}, limit)
		if limit < int64(len(body)) {
			if !errors.Is(err, batches.ErrBatchTooLarge) || !slices.Equal(ids, []string{"1:first"}) {
				t.Errorf("partial %v %v", ids, err)
			}
			continue
		}
		if err != nil || n != limit || cursor.Line != 2 || digest != fmt.Sprintf("%x", sha256.Sum256([]byte(body))) ||
			cursor.PrefixSHA256 != digest || !slices.Equal(ids, []string{"1:first", "2:second"}) {
			t.Errorf("complete %v %+v %d %q %v", ids, cursor, n, digest, err)
		}
	}
}
