package estimate

import (
	"encoding/json"
	"slices"
	"strconv"
	"testing"

	"github.com/tyk-swe/olp/tests/fixtures"
)

type fixture struct {
	Name     string   `json:"name"`
	Encoding string   `json:"encoding"`
	Text     string   `json:"text"`
	Tokens   []uint32 `json:"tokens"`
}

func loadFixtures(t testing.TB, file string) []fixture {
	t.Helper()
	data, err := fixtures.Files.ReadFile("tokens/" + file)
	if err != nil {
		t.Fatal(err)
	}
	var out []fixture
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	return out
}

func encodingNamed(t testing.TB, name string) *Encoding {
	t.Helper()
	for _, e := range []*Encoding{O200kBase, CL100kBase} {
		if e.Name() == name {
			return e
		}
	}
	t.Fatalf("no encoding named %q", name)
	return nil
}

func encodeTokens(e *Encoding, text string) ([]uint32, error) {
	if err := e.load(); err != nil {
		return nil, err
	}
	var ids []uint32
	for i := 0; i < len(text); {
		end := e.scan(e.classes, text, i)
		ids = appendPiece(e.vocab, ids, text[i:end])
		i = end
	}
	return ids, nil
}

func appendPiece(v *vocab, dst []uint32, p string) []uint32 {
	if r := v.rank(p); r != noRank {
		return append(dst, r)
	}
	if len(p) <= smallPiece {
		var bounds [smallPiece + 1]uint8
		n := v.mergeSmall(p, &bounds)
		for i := range n {
			dst = append(dst, v.rank(p[bounds[i]:bounds[i+1]]))
		}
		return dst
	}
	for len(p) > maxPiece {
		n := chunkLen(p)
		dst = appendLarge(v, dst, p[:n])
		p = p[n:]
	}
	return appendLarge(v, dst, p)
}

func appendLarge(v *vocab, dst []uint32, p string) []uint32 {
	sc := getScratch(len(p))
	defer sc.release()
	v.mergeLarge(p, sc)
	for i, n := 0, len(p); i < n; i = int(sc.next[i]) {
		dst = append(dst, v.rank(p[i:sc.next[i]]))
	}
	return dst
}

func TestOracleFixtures(t *testing.T) {
	for _, file := range []string{"o200k_base.json", "cl100k_base.json"} {
		fixtures := loadFixtures(t, file)
		if len(fixtures) < 400 {
			t.Fatalf("%s holds %d fixtures, want the full corpus", file, len(fixtures))
		}
		for _, f := range fixtures {
			t.Run(f.Encoding+"/"+f.Name, func(t *testing.T) {
				e := encodingNamed(t, f.Encoding)
				ids, err := encodeTokens(e, f.Text)
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(ids, f.Tokens) {
					t.Fatalf("encode differs from tiktoken: %s", firstDifference(ids, f.Tokens))
				}
				n, err := e.Count(f.Text)
				if err != nil {
					t.Fatal(err)
				}
				if n != len(f.Tokens) {
					t.Fatalf("Count = %d, tiktoken counts %d", n, len(f.Tokens))
				}
			})
		}
	}
}

func firstDifference(got, want []uint32) string {
	for i := range min(len(got), len(want)) {
		if got[i] != want[i] {
			return "token " + strconv.Itoa(i) + " is " + strconv.Itoa(int(got[i])) + ", want " + strconv.Itoa(int(want[i])) + " (of " + strconv.Itoa(len(got)) + " and " + strconv.Itoa(len(want)) + ")"
		}
	}
	return "got " + strconv.Itoa(len(got)) + " tokens, want " + strconv.Itoa(len(want))
}

func BenchmarkCount(b *testing.B) {
	for _, tc := range []struct {
		name string
		file string
		enc  *Encoding
	}{
		{name: "cl100k_base", file: "cl100k_base.json", enc: CL100kBase},
		{name: "o200k_base", file: "o200k_base.json", enc: O200kBase},
	} {
		b.Run(tc.name, func(b *testing.B) {
			fx := loadFixtures(b, tc.file)
			if err := tc.enc.load(); err != nil {
				b.Fatal(err)
			}
			var totalBytes int64
			for _, f := range fx {
				totalBytes += int64(len(f.Text))
			}
			b.SetBytes(totalBytes)
			b.ReportAllocs()
			for b.Loop() {
				for _, f := range fx {
					if _, err := tc.enc.Count(f.Text); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}
