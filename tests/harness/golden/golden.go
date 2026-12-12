package golden

import (
	"encoding/json"
	"flag"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/tests/fidelity"
)

var update = flag.Bool("update", false, "rewrite golden files from the current behavior")

type Case struct {
	Name string
	Run  func(*testing.T) any
}

func Check(t *testing.T, path string, cases []Case) {
	t.Helper()
	check(t, path, cases, compact)
}

func CheckIndented(t *testing.T, path string, cases []Case) {
	t.Helper()
	check(t, path, cases, func(rows map[string]json.RawMessage) ([]byte, error) {
		data, err := json.MarshalIndent(rows, "", "  ")
		return append(data, '\n'), err
	})
}

func compact(rows map[string]json.RawMessage) ([]byte, error) {
	var lines []string
	for _, name := range slices.Sorted(maps.Keys(rows)) {
		lines = append(lines, strconv.Quote(name)+": "+string(rows[name]))
	}
	return []byte("{\n" + strings.Join(lines, ",\n") + "\n}\n"), nil
}

func check(t *testing.T, path string, cases []Case, encode func(map[string]json.RawMessage) ([]byte, error)) {
	t.Helper()
	var want map[string]json.RawMessage
	if !*update {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &want); err != nil {
			t.Fatal(err)
		}
	}
	rows := make(map[string]json.RawMessage, len(cases))
	for _, c := range cases {
		if _, exists := rows[c.Name]; exists {
			t.Fatalf("duplicate case %q", c.Name)
		}
		if !*update && want[c.Name] == nil {
			t.Fatalf("missing golden for %q", c.Name)
		}
		rows[c.Name] = nil
	}
	if !*update && len(rows) != len(want) {
		t.Fatalf("golden holds %d cases but suite declares %d", len(want), len(rows))
	}
	results := make([]json.RawMessage, len(cases))
	t.Run("cases", func(t *testing.T) {
		for i, c := range cases {
			t.Run(c.Name, func(t *testing.T) {
				t.Parallel()
				data, err := json.Marshal(c.Run(t))
				if err != nil {
					t.Fatal(err)
				}
				if *update {
					results[i] = data
					return
				}
				if err := fidelity.CompareJSON(want[c.Name], data); err != nil {
					t.Errorf("behavior changed: %v\nwant %s\ngot  %s", err, want[c.Name], data)
				}
			})
		}
	})
	if !*update || t.Failed() {
		return
	}
	for i, c := range cases {
		if results[i] == nil {
			t.Fatalf("cannot update %s without running every case", path)
		}
		rows[c.Name] = results[i]
	}
	data, err := encode(rows)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}
