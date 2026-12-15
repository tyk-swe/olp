package bundle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

func tarGz(t *testing.T, write func(*tar.Writer)) *bytes.Buffer {
	t.Helper()
	var data bytes.Buffer
	gz := gzip.NewWriter(&data)
	writer := tar.NewWriter(gz)
	write(writer)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return &data
}

func archive(t *testing.T, name string, kind byte) *bytes.Buffer {
	t.Helper()
	return tarGz(t, func(writer *tar.Writer) {
		for _, entry := range []tar.Header{
			{Name: "repo/other/index.js", Typeflag: tar.TypeReg},
			{Name: name, Typeflag: kind, Linkname: "../../outside"},
		} {
			if err := writer.WriteHeader(&entry); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func TestArchiveSubdirectory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := unpack(dir, "pkg", archive(t, "repo/pkg/index.js", tar.TypeReg)); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "index.js" {
		t.Fatalf("extracted %v, %v", entries, err)
	}
	for _, kind := range []byte{tar.TypeLink, tar.TypeSymlink, tar.TypeFifo} {
		if err := unpack(t.TempDir(), "pkg", archive(t, "repo/pkg/file", kind)); err == nil {
			t.Fatalf("accepted type %c", kind)
		}
	}
	if err := unpack(t.TempDir(), "pkg", archive(t, "repo/pkg/../outside", tar.TypeReg)); err == nil {
		t.Fatal("accepted traversal")
	}
}

func TestDependencyDigest(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	deps := filepath.Join(dir, "node_modules")
	if err := os.Mkdir(deps, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"one.js", "two.js"} {
		if err := os.WriteFile(filepath.Join(deps, name), []byte("same"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(deps, "entry.js")
	if err := os.Symlink("one.js", link); err != nil {
		t.Fatal(err)
	}
	digest := func() string {
		t.Helper()
		build, err := snapshot(t.Context(), dir, Build{Name: "plugin"})
		if err != nil {
			t.Fatal(err)
		}
		return build.Digest
	}
	original := digest()
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("two.js", link); err != nil {
		t.Fatal(err)
	}
	retargeted := digest()
	if retargeted == original {
		t.Fatal("retargeting dependency link retained digest")
	}
	if err := os.WriteFile(filepath.Join(deps, "one.js"), []byte("edit"), 0600); err != nil {
		t.Fatal(err)
	}
	if digest() == retargeted {
		t.Fatal("editing unlinked dependency retained digest")
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(deps, "outside")); err != nil {
		t.Fatal(err)
	}
	if _, err := snapshot(t.Context(), dir, Build{Name: "plugin"}); err == nil {
		t.Fatal("accepted external dependency link")
	}
}

func TestRegistrySources(t *testing.T) {
	t.Parallel()
	names := []string{"@magpie-community/sample", "external", "@magpie-community-extra/sample"}
	for _, name := range []string{"external@latest", "External", "middleware", "@magpie-community/unknown", ""} {
		if _, err := registrySource(names, name); err == nil {
			t.Errorf("accepted %q", name)
		}
	}
	for name, want := range map[string]string{
		"@magpie-community/sample":       pluginsSource,
		"external":                       "npm:external",
		"@magpie-community-extra/sample": "npm:@magpie-community-extra/sample",
	} {
		if got, err := registrySource(names, name); err != nil || got != want {
			t.Errorf("source for %s = %q, %v", name, got, err)
		}
	}
}

func TestExtractProvider(t *testing.T) {
	t.Parallel()
	const manifest = `{"name":"@magpie-community/sample"}`
	data := tarGz(t, func(w *tar.Writer) {
		for _, entry := range []struct{ name, body string }{
			{"package.json", manifest},
			{"packages/sample/package.json", `{"name":"other"}`},
			{"packages/sample/nested/package.json", manifest},
			{"packages/sample/other.js", "unrelated"},
			{"packages/actual/main.js", "selected"},
			{"packages/actual/package.json", manifest},
			{"packages/actual/.env", "private"},
			{"packages/actual-other/leak.js", "unrelated"},
		} {
			if err := w.WriteHeader(&tar.Header{Name: "repo/" + entry.name, Size: int64(len(entry.body))}); err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write([]byte(entry.body)); err != nil {
				t.Fatal(err)
			}
		}
	})
	plugin := t.TempDir()
	source, err := extractProvider(t.TempDir(), plugin, "@magpie-community/sample", bytes.NewReader(data.Bytes()))
	if err != nil || source != pluginsSource+":packages/actual" {
		t.Fatalf("source = %q, %v", source, err)
	}
	entries, err := os.ReadDir(plugin)
	if err != nil || len(entries) != 2 {
		t.Fatalf("extracted %v, %v", entries, err)
	}
	for file, want := range map[string]string{"main.js": "selected", "package.json": manifest} {
		if got, err := os.ReadFile(filepath.Join(plugin, file)); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v", file, got, err)
		}
	}
	if _, err := extractProvider(t.TempDir(), t.TempDir(), "@magpie-community/missing", data); err == nil {
		t.Fatal("accepted missing package")
	}
}

func TestUploadedPackage(t *testing.T) {
	t.Parallel()
	for _, prefix := range []string{"package/", "./", ""} {
		data := tarGz(t, func(w *tar.Writer) {
			for name, content := range map[string]string{"package.json": `{"name":"demo","main":"src/index.js"}`, "src/index.js": "export default 1"} {
				if err := w.WriteHeader(&tar.Header{Name: prefix + name, Mode: 0600, Size: int64(len(content))}); err != nil {
					t.Fatal(err)
				}
				if _, err := w.Write([]byte(content)); err != nil {
					t.Fatal(err)
				}
			}
		})
		file := filepath.Join(t.TempDir(), "demo.tgz")
		if err := os.WriteFile(file, data.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(t.TempDir(), "snapshot")
		b, err := Stage(t.Context(), dir, file, false)
		if err != nil || b.Name != "demo" {
			t.Fatal("cannot stage package", prefix, err)
		}
		if js, err := os.ReadFile(filepath.Join(dir, "plugin", "src", "index.js")); err != nil || string(js) != "export default 1" {
			t.Fatal("lost package entry", prefix, err)
		}
	}
}
