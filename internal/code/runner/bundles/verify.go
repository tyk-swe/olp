package bundles

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strings"

	"github.com/tyk-swe/olp/internal/code/runner/bundle"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
)

type entry struct {
	kind   byte
	target string
}

func Verify(ctx context.Context, data []byte, m protocol.Manifest) error {
	b := bundle.Build{Name: m.Name, Version: m.Version, Source: m.Source, Pi: m.Pi, Digest: m.PackageDigest}
	sum, err := bundle.NewPackageHash(b)
	if err != nil {
		return err
	}
	entries := map[string]entry{".": {kind: tar.TypeDir}}
	invalid := errors.New("bundle digest or metadata mismatch")
	previous := ""
	err = walkArchive(ctx, data, func(h *tar.Header, src *tar.Reader) error {
		if _, exists := entries[h.Name]; exists {
			return fmt.Errorf("duplicate archive path %q", h.Name)
		}
		mode := fs.FileMode(h.Mode) & 0111
		switch h.Typeflag {
		case tar.TypeDir:
			mode |= fs.ModeDir | 0100
		case tar.TypeReg:
		case tar.TypeSymlink:
			if !validLink(h.Name, h.Linkname) {
				return invalid
			}
			mode = fs.ModeSymlink | 0777
		default:
			return invalid
		}
		entries[h.Name] = entry{h.Typeflag, h.Linkname}
		switch h.Name {
		case "build.json":
			expected, err := json.Marshal(b)
			if err != nil || h.Size != int64(len(expected)) {
				return invalid
			}
			raw, err := io.ReadAll(src)
			if err != nil || !bytes.Equal(raw, expected) {
				return invalid
			}
		case "manifest.json":
			if h.Size > 1<<20 {
				return invalid
			}
			raw, err := io.ReadAll(src)
			var embedded protocol.Manifest
			if err != nil || json.Unmarshal(raw, &embedded) != nil || embedded.Digest() != m.Digest() {
				return invalid
			}
		case "plugin":
			if !mode.IsDir() {
				return invalid
			}
			return sum.Add(".", mode, 0, "", nil)
		default:
			if name, ok := strings.CutPrefix(h.Name, "plugin/"); ok {
				key := strings.ReplaceAll(name, "/", "\x00")
				if key <= previous {
					return errors.New("plugin entries out of directory walk order")
				}
				previous = key
				return sum.Add(name, mode, h.Size, h.Linkname, src)
			}
			_, err := io.Copy(io.Discard, src)
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	if entries["build.json"].kind != tar.TypeReg || entries["manifest.json"].kind != tar.TypeReg || entries["plugin"].kind != tar.TypeDir || sum.Digest() != m.PackageDigest {
		return invalid
	}
	for name, e := range entries {
		if e.kind == tar.TypeSymlink && !resolves(entries, name) {
			return fmt.Errorf("unsafe bundle link %q", name)
		}
	}
	return nil
}

func resolves(entries map[string]entry, name string) bool {
	root := "."
	if strings.HasPrefix(name, "plugin/") {
		root = "plugin"
	}
	dir := path.Dir(name)
	pending := entries[name].target
	for links := 1; links <= 40; {
		if entries[dir].kind != tar.TypeDir {
			return false
		}
		part, rest, more := strings.Cut(pending, "/")
		switch part {
		case "", ".":
		case "..":
			if dir == root {
				return false
			}
			dir = path.Dir(dir)
		default:
			next := path.Join(dir, part)
			item, ok := entries[next]
			if !ok {
				return false
			}
			if item.kind == tar.TypeSymlink {
				links++
				pending = item.target
				if more {
					pending += "/" + rest
				}
				continue
			}
			dir = next
		}
		if !more {
			return true
		}
		pending = rest
	}
	return false
}
