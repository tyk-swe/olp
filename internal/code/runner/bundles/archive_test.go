package bundles_test

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/tyk-swe/olp/internal/code/runner/bundle"
	"github.com/tyk-swe/olp/internal/code/runner/bundles"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
)

func put(t *testing.T, dir, name, data string) string {
	t.Helper()
	file := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestArchivePreservesStagedBuild(t *testing.T) {
	t.Parallel()
	source := t.TempDir()
	put(t, source, "package.json", `{"name":"example","main":"src/index.js"}`)
	put(t, source, "src.js", "module")
	script := put(t, source, "src/index.js", "export default 1")
	if err := os.Chmod(script, 0755); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "staged")
	build, err := bundle.Stage(t.Context(), dir, source, false)
	if err != nil {
		t.Fatal(err)
	}
	m := protocol.Manifest{Name: build.Name, Version: build.Version, Source: build.Source, PackageDigest: build.Digest, Pi: build.Pi}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	put(t, dir, "manifest.json", string(raw))
	data, _, err := bundles.Pack(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := bundles.Verify(t.Context(), data, m); err != nil {
		t.Fatal(err)
	}
	put(t, dir, "plugin/src/index.js", "export default 2")
	changed, _, err := bundles.Pack(t.Context(), dir)
	if err != nil || bundles.Verify(t.Context(), changed, m) == nil {
		t.Fatal("changed package passed verification", err)
	}
	dest := filepath.Join(t.TempDir(), "extracted")
	if err := bundles.Unpack(t.Context(), dest, data); err != nil {
		t.Fatal(err)
	}
	if verified, err := bundle.Verify(t.Context(), dest); err != nil || verified != build {
		t.Fatalf("verified build %+v, %v, want %+v", verified, err, build)
	}
}

func TestArchiveRoundTrip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	put(t, dir, "build.json", "{}")
	script := put(t, dir, "plugin/node_modules/pkg/cli.js", "run")
	if err := os.Chmod(script, 0755); err != nil {
		t.Fatal(err)
	}
	link := "plugin/node_modules/.bin/tool"
	if err := os.Mkdir(filepath.Dir(filepath.Join(dir, link)), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../pkg/cli.js", filepath.Join(dir, link)); err != nil {
		t.Fatal(err)
	}
	data, digest, err := bundles.Pack(t.Context(), dir)
	if err != nil || digest != protocol.Digest(data) {
		t.Fatalf("pack digest %q, %v", digest, err)
	}
	dest := filepath.Join(t.TempDir(), "snapshot")
	if err := bundles.Unpack(t.Context(), dest, data); err != nil {
		t.Fatal(err)
	}
	target, err := os.Readlink(filepath.Join(dest, link))
	if err != nil || target != "../pkg/cli.js" {
		t.Fatalf("link %q, %v", target, err)
	}
	got, err := os.ReadFile(filepath.Join(dest, link))
	if err != nil || string(got) != "run" {
		t.Fatalf("script %q, %v", got, err)
	}
	if err := os.Chtimes(script, time.Unix(10, 0), time.Unix(10, 0)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(script, 0711); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{dir, dest} {
		again, _, err := bundles.Pack(t.Context(), root)
		if err != nil || !bytes.Equal(data, again) {
			t.Fatalf("archive changed after normalization or extraction, %v", err)
		}
	}
	if err := bundles.Unpack(t.Context(), dest, data); err == nil {
		t.Fatal("overwrote existing snapshot")
	}
	if err := bundles.Unpack(t.Context(), dest+"bad", data[:len(data)-1]); err == nil {
		t.Fatal("accepted truncated archive")
	}
}

func compressed(t *testing.T, headers ...tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for _, h := range headers {
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = enc.Close() }()
	return enc.EncodeAll(buf.Bytes(), nil)
}

func TestRejectUnsafeArchive(t *testing.T) {
	t.Parallel()
	modules := tar.Header{Name: "node_modules", Typeflag: tar.TypeDir}
	regular := tar.Header{Name: "file", Typeflag: tar.TypeReg}
	for _, headers := range [][]tar.Header{
		{{Name: "../outside"}}, {{Name: "/absolute"}}, {{Name: `a\b`}},
		{regular, regular},
		{regular, {Name: "alias", Typeflag: tar.TypeLink, Linkname: "file"}},
		{regular, {Name: "alias", Typeflag: tar.TypeSymlink, Linkname: "file"}},
		{modules, {Name: "node_modules/link", Typeflag: tar.TypeSymlink, Linkname: "../../outside"}},
		{modules, {Name: "node_modules/link", Typeflag: tar.TypeSymlink, Linkname: ".."}, {Name: "node_modules/link/alias"}},
	} {
		dest := filepath.Join(t.TempDir(), "dest")
		if err := bundles.Unpack(t.Context(), dest, compressed(t, headers...)); err == nil {
			t.Errorf("accepted %+v", headers)
		}
		if _, err := os.Stat(dest); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("partial destination left, %v", err)
		}
	}
}

func TestPackRejectsUnsafeSnapshot(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	put(t, dir, "build.json", "{}")
	link := filepath.Join(dir, "plugin/node_modules/link")
	if err := os.MkdirAll(filepath.Dir(link), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../build.json", link); err != nil {
		t.Fatal(err)
	}
	if _, _, err := bundles.Pack(t.Context(), dir); err == nil {
		t.Fatal("accepted link outside plugin")
	}
	large := t.TempDir()
	if err := os.Truncate(put(t, large, "big", ""), bundles.MaxUncompressed+1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := bundles.Pack(t.Context(), large); err == nil {
		t.Fatal("accepted oversized file")
	}
}
