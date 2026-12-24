package bundle

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

type reason string

func (r reason) Error() string { return string(r) }

func StageReason(err error) string {
	if r, ok := errors.AsType[reason](err); ok {
		return string(r)
	}
	if pathErr, ok := errors.AsType[*os.PathError](err); ok {
		return pathErr.Error()
	}
	return "check package source and destination"
}

type Build struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Source  string `json:"source"`
	Digest  string `json:"digest"`
	Pi      bool   `json:"pi"`
}

func Stage(ctx context.Context, dir string, source string, pi bool) (Build, error) {
	if err := ctx.Err(); err != nil {
		return Build{}, err
	}
	dest, err := filepath.Abs(dir)
	if err != nil {
		return Build{}, err
	}
	if err := os.Mkdir(dest, 0700); err != nil {
		return Build{}, err
	}
	build, err := stage(ctx, dest, source, pi)
	if err != nil {
		return Build{}, errors.Join(err, os.RemoveAll(dest))
	}
	return build, nil
}

func stage(ctx context.Context, dir, source string, pi bool) (Build, error) {
	plugin := filepath.Join(dir, "plugin")
	if err := os.Mkdir(plugin, 0700); err != nil {
		return Build{}, err
	}
	work := filepath.Join(dir, "prepare")
	if err := os.Mkdir(work, 0700); err != nil {
		return Build{}, err
	}
	origin, err := populate(ctx, work, plugin, source)
	if err != nil {
		return Build{}, err
	}
	data, err := os.ReadFile(filepath.Join(plugin, "package.json"))
	if err != nil {
		return Build{}, err
	}
	var pkg manifest
	if err := json.Unmarshal(data, &pkg); err != nil {
		return Build{}, reason("invalid package.json")
	}
	if name, ok := strings.CutPrefix(source, "community:"); ok && pkg.Name != name {
		return Build{}, reason("package name differs from community registry")
	}
	if pkg.Name == "" || !safeEntry(pkg.Main) || !safeEntry(pkg.Module) {
		return Build{}, reason("invalid package name or entry point")
	}
	if err := install(ctx, work, plugin, pkg, pi); err != nil {
		return Build{}, errors.Join(err, reason("check dependency requirements and npm installation"))
	}
	if err := os.RemoveAll(work); err != nil {
		return Build{}, err
	}
	build, err := snapshot(ctx, plugin, Build{Name: pkg.Name, Version: pkg.Version, Source: origin, Pi: pi})
	if err != nil {
		return Build{}, err
	}
	return build, writeJSON(filepath.Join(dir, "build.json"), build)
}

func safeEntry(entry string) bool {
	return entry == "" || (filepath.IsLocal(entry) && !strings.ContainsAny(entry, "\\:\x00"))
}

func writeJSON(name string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return os.WriteFile(name, data, 0600)
}

func Verify(ctx context.Context, dir string) (Build, error) {
	for _, name := range []string{dir, filepath.Join(dir, "plugin"), filepath.Join(dir, "build.json")} {
		info, err := os.Lstat(name)
		if err != nil {
			return Build{}, err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return Build{}, fmt.Errorf("unsafe snapshot path %q", name)
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "build.json"))
	if err != nil {
		return Build{}, err
	}
	var build Build
	if err := json.Unmarshal(data, &build); err != nil {
		return Build{}, err
	}
	actual, err := snapshot(ctx, filepath.Join(dir, "plugin"), build)
	if err != nil {
		return Build{}, err
	}
	canonical, err := json.Marshal(actual)
	if err != nil || !bytes.Equal(canonical, data) {
		return Build{}, errors.New("bundle digest or metadata mismatch")
	}
	return actual, nil
}

func snapshot(ctx context.Context, plugin string, b Build) (build Build, retErr error) {
	root, err := os.OpenRoot(plugin)
	if err != nil {
		return Build{}, err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	sum, err := NewPackageHash(b)
	if err != nil {
		return Build{}, err
	}
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			file, err := root.Open(name)
			if err != nil {
				return err
			}
			return errors.Join(sum.Add(name, info.Mode(), info.Size(), "", file), file.Close())
		}
		if d.Type()&fs.ModeSymlink != 0 {
			target, err := root.Readlink(name)
			if err != nil {
				return err
			}
			if _, err := root.Stat(name); err != nil {
				return err
			}
			return sum.Add(name, info.Mode(), 0, target, nil)
		}
		return sum.Add(name, info.Mode(), 0, "", nil)
	})
	if err != nil {
		return Build{}, err
	}
	return Build{Name: b.Name, Version: b.Version, Source: b.Source, Pi: b.Pi, Digest: sum.Digest()}, nil
}

type PackageHash struct{ sum hash.Hash }

func NewPackageHash(b Build) (PackageHash, error) {
	sum := sha256.New()
	meta := Build{Name: b.Name, Version: b.Version, Source: b.Source, Pi: b.Pi}
	return PackageHash{sum}, json.NewEncoder(sum).Encode(meta)
}

func (p PackageHash) Digest() string { return hex.EncodeToString(p.sum.Sum(nil)) }

func (p PackageHash) Add(name string, mode fs.FileMode, size int64, target string, data io.Reader) error {
	_, _ = fmt.Fprintf(p.sum, "%d:%s:%d:", len(name), name, mode&(fs.ModeType|0111))
	switch {
	case mode.IsDir():
		return nil
	case mode.IsRegular():
		_, _ = fmt.Fprintf(p.sum, "%d:", size)
		_, err := io.Copy(p.sum, data)
		return err
	case mode&fs.ModeSymlink != 0 && strings.HasPrefix(name, "node_modules/"):
		_, _ = fmt.Fprintf(p.sum, "%d:%s", len(target), target)
		return nil
	default:
		return fmt.Errorf("unsafe bundle file %q", name)
	}
}
