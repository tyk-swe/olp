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

func TestReadPagesResumesFromCheckpointWithoutDuplicates(t *testing.T) {
	lines := make([][]byte, 2*batches.PageSize+50)
	want := make([]string, len(lines))
	for i := range lines {
		want[i] = fmt.Sprintf("request-%d", i)
		lines[i] = fmt.Appendf(nil, `{"custom_id":%q,"response":{"status_code":200,"body":{"id":"result","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}}}`+"\n", want[i])
	}
	input := bytes.Join(lines, nil)
	errStop := errors.New("stop")
	read := func(body []byte, from batches.Cursor, commitLimit int) ([]string, batches.Cursor, batches.Cursor, error) {
		var committed []string
		var checkpoint batches.Cursor
		commits := 0
		final, _, _, err := readPages(bytes.NewReader(body), from, "file-out", batches.PhaseOutput,
			func(line []byte, _ int64) (batches.Result, error) {
				return parseLine(line, "/v1/chat/completions", false)
			},
			func(page []batches.Result, cursor batches.Cursor) error {
				if commits == commitLimit {
					return errStop
				}
				commits++
				for _, result := range page {
					committed = append(committed, result.CustomID)
				}
				checkpoint = cursor
				return nil
			}, batches.MaxBatchBytes)
		return committed, checkpoint, final, err
	}

	first, checkpoint, _, err := read(input, batches.Cursor{}, 1)
	if !errors.Is(err, errStop) || len(first) != batches.PageSize {
		t.Fatalf("interrupted read committed %d results, err %v", len(first), err)
	}
	partial := bytes.Join(lines[:3], nil)
	parsed, partialCursor, _, parseErr := read(append(partial, '{'), batches.Cursor{}, -1)
	if parseErr == nil || !slices.Equal(parsed, want[:3]) {
		t.Fatalf("truncated fourth record committed %v, error %v", parsed, parseErr)
	}
	repaired, _, _, err := read(input, partialCursor, -1)
	if err != nil || !slices.Equal(repaired, want[3:]) {
		t.Fatalf("resuming the repaired file committed %d records, error %v", len(repaired), err)
	}
	rest, _, final, err := read(input, checkpoint, -1)
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Concat(first, rest); !slices.Equal(got, want) {
		t.Fatalf("resumed read committed %d results, want each of %d exactly once", len(got), len(want))
	}
	if again, _, _, err := read(input, final, -1); err != nil || len(again) != 0 {
		t.Fatalf("rereading a finished file committed %d results, err %v", len(again), err)
	}

	tampered := bytes.Join(slices.Concat(lines[:3], [][]byte{bytes.Replace(lines[3], []byte(`"prompt_tokens":2`), []byte(`"prompt_tokens":9`), 1)}, lines[4:]), nil)
	for name, body := range map[string][]byte{"rewritten prefix": tampered, "truncated file": bytes.Join(lines[:50], nil)} {
		if committed, _, _, err := read(body, checkpoint, -1); !errors.Is(err, batches.ErrCursorConflict) || len(committed) != 0 {
			t.Errorf("%s: committed %d results, err %v, want cursor conflict", name, len(committed), err)
		}
	}
}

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
