package bundle_test

import (
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/code/runner/bundle"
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

func stage(t *testing.T, source string) (string, bundle.Build) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "snapshot")
	build, err := bundle.Stage(t.Context(), dir, source, false)
	if err != nil {
		t.Fatal(err)
	}
	verified, err := bundle.Verify(t.Context(), dir)
	if err != nil || verified != build {
		t.Fatalf("verify = %+v, %v, want %+v", verified, err, build)
	}
	return dir, build
}

func TestLocalSnapshot(t *testing.T) {
	t.Parallel()
	source := t.TempDir()
	const manifest = `{"name":"example","version":"1.2.3","main":"src/index.js"}`
	put(t, source, "package.json", manifest)
	put(t, source, "src/index.js", "export default 1")
	excluded := []string{".git/config", "node_modules/lib/index.js", "src/.env.local", ".npmrc", "private.key"}
	for _, file := range excluded {
		put(t, source, file, "private")
	}
	dir, build := stage(t, source)
	if digest, err := hex.DecodeString(build.Digest); err != nil || len(digest) != 32 || build.Name != "example" || build.Version != "1.2.3" || build.Pi {
		t.Fatalf("unexpected build %+v", build)
	}
	for _, file := range excluded {
		if _, err := os.Stat(filepath.Join(dir, "plugin", file)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("excluded %s: %v", file, err)
		}
	}
	other := t.TempDir()
	put(t, other, "src/index.js", "export default 1")
	put(t, other, "package.json", manifest)
	_, same := stage(t, other)
	if same != build {
		t.Fatalf("relocated package changed build %+v to %+v", build, same)
	}
	put(t, source, "src/index.js", "export default 2")
	_, changed := stage(t, source)
	if changed.Digest == build.Digest {
		t.Fatal("changed source retained digest")
	}
	if _, err := bundle.Stage(t.Context(), dir, source, false); err == nil {
		t.Fatal("replaced existing snapshot")
	}
	data, err := os.ReadFile(filepath.Join(dir, "plugin", "src", "index.js"))
	if err != nil || string(data) != "export default 1" {
		t.Fatalf("snapshot = %q, %v", data, err)
	}
	if verified, err := bundle.Verify(t.Context(), dir); err != nil || verified != build {
		t.Fatalf("original snapshot changed: %+v, %v", verified, err)
	}
}

func TestVerifyTampering(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"contents", "executable", "dependency", "metadata", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			source := put(t, t.TempDir(), "example.ts", "export default 1")
			dir, _ := stage(t, source)
			plugin := filepath.Join(dir, "plugin")
			switch kind {
			case "contents":
				put(t, plugin, "example.ts", "export default 2")
			case "executable":
				if err := os.Chmod(filepath.Join(plugin, "example.ts"), 0700); err != nil {
					t.Fatal(err)
				}
			case "dependency":
				put(t, plugin, "node_modules/library/index.js", "export default 1")
			case "metadata":
				data, err := os.ReadFile(filepath.Join(dir, "build.json"))
				if err != nil {
					t.Fatal(err)
				}
				put(t, dir, "build.json", strings.Replace(string(data), "example", "different", 1))
			case "symlink":
				if err := os.Symlink(source, filepath.Join(plugin, "other.ts")); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := bundle.Verify(t.Context(), dir); err == nil {
				t.Fatal("verified altered snapshot")
			}
		})
	}
}

func reject(t *testing.T, source string) {
	t.Helper()
	dest := filepath.Join(t.TempDir(), "snapshot")
	if _, err := bundle.Stage(t.Context(), dest, source, false); err == nil {
		t.Fatalf("accepted %q", source)
	}
	if _, err := os.Lstat(dest); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial snapshot: %v", err)
	}
}

func TestUnsafeSources(t *testing.T) {
	t.Parallel()
	for _, spec := range []string{"npm:../file", "npm:pkg@file:../file", "npm:--help", "npm:pkg@foo.tgz", "git+https://github.com/org/repo#-main", "git+https://github.com/org/repo#" + strings.Repeat("a", 40) + ":../plugin"} {
		reject(t, spec)
	}
	source := t.TempDir()
	for _, field := range []string{`"main":"../outside.js"`, `"dependencies":{"dep":"file:../outside"}`, `"optionalDependencies":{"dep":"org/repo"}`, `"peerDependencies":{"dep":"git+https://github.com/org/repo"}`} {
		put(t, source, "package.json", `{"name":"example",`+field+`}`)
		reject(t, source)
	}
	put(t, source, "package.json", `{"name":"example"}`)
	link := filepath.Join(source, "index.js")
	if err := os.Symlink(put(t, t.TempDir(), "outside.js", "private"), link); err != nil {
		t.Fatal(err)
	}
	reject(t, source)
	reject(t, link)
}
