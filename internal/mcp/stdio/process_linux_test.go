package stdio

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPinnedProcess(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "echo")
	script := `#!/bin/sh
echo diagnostic >&2
while IFS= read -r line; do
 printf '%s\n' "$line"
done
`
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "data"), []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	d := New(dir)
	files, err := d.List()
	if err != nil || len(files) != 1 || files[0].Name != "echo" || files[0].Size != int64(len(script)) {
		t.Fatal(files, err)
	}
	f := files[0]
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := d.Start(ctx, f.Name, f.Digest, time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	p, err := d.Start(t.Context(), f.Name, f.Digest, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	if err := os.WriteFile(path, []byte("changed"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Start(t.Context(), f.Name, f.Digest, time.Minute); !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
	out := bufio.NewReader(p.Stdout)
	for _, frame := range []string{`{"id":1}`, `{"id":"two"}`} {
		if _, err := io.WriteString(p.Stdin, frame+"\n"); err != nil {
			t.Fatal(err)
		}
		if got, err := out.ReadString('\n'); err != nil || got != frame+"\n" {
			t.Fatal(got, err)
		}
	}
	if err := p.Close(); err != nil {
		t.Error(err)
	}
}
