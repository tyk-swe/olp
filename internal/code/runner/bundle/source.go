package bundle

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

func populate(ctx context.Context, work, plugin, source string) (string, error) {
	switch {
	case strings.HasPrefix(source, "community:"):
		return community(ctx, work, plugin, strings.TrimPrefix(source, "community:"))
	case strings.HasPrefix(source, "npm:"):
		return source, pack(ctx, work, plugin, strings.TrimPrefix(source, "npm:"))
	case strings.HasPrefix(source, "git+"):
		return source, github(ctx, plugin, source)
	default:
		return "local", local(ctx, plugin, source)
	}
}

func excluded(name string) bool {
	lower := strings.ToLower(name)
	switch lower {
	case "node_modules", ".git", ".npmrc", ".yarnrc", ".yarnrc.yml", ".netrc", ".ssh", ".aws", ".gnupg", ".envrc", "id_rsa", "id_ed25519", "credentials.json", "secrets.json":
		return true
	}
	return strings.HasPrefix(lower, ".env") || strings.HasSuffix(lower, ".pem") || strings.HasSuffix(lower, ".key") || strings.HasSuffix(lower, ".p12")
}

func local(ctx context.Context, plugin, source string) error {
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return copyPackage(ctx, source, plugin)
	}
	name := info.Name()
	switch filepath.Ext(name) {
	case ".js", ".ts", ".mjs":
	default:
		return errors.New("expected a package directory or JS, MJS or TS file")
	}
	if !info.Mode().IsRegular() || excluded(name) {
		return errors.New("unsafe plugin source")
	}
	f, err := os.Open(source)
	if err != nil {
		return err
	}
	if err := errors.Join(save(filepath.Join(plugin, name), info.Mode(), f), f.Close()); err != nil {
		return err
	}
	return writeJSON(filepath.Join(plugin, "package.json"), manifest{Name: strings.TrimSuffix(name, filepath.Ext(name)), Main: "./" + name, Type: "module"})
}

func copyPackage(ctx context.Context, source, plugin string) (retErr error) {
	root, err := os.OpenRoot(source)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	dest, err := os.Stat(filepath.Dir(plugin))
	if err != nil {
		return err
	}
	return fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if name == "." {
			return nil
		}
		if excluded(d.Name()) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if os.SameFile(info, dest) {
			return errors.New("destination inside source")
		}
		file := filepath.FromSlash(name)
		if d.IsDir() {
			return nil
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unsafe source file %q", name)
		}
		f, err := root.Open(file)
		if err != nil {
			return err
		}
		return errors.Join(save(filepath.Join(plugin, file), info.Mode(), f), f.Close())
	})
}

func save(name string, mode fs.FileMode, r io.Reader) error {
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600|mode&0111)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(f, r)
	return errors.Join(copyErr, f.Close())
}

var gitSource = regexp.MustCompile(`^git\+https://github\.com/([a-zA-Z0-9_-]+)/([a-zA-Z0-9_.-]+)#([a-fA-F0-9]{40})(?::([a-zA-Z0-9_./-]+))?$`)

func github(ctx context.Context, plugin, source string) error {
	parts := gitSource.FindStringSubmatch(source)
	if parts == nil {
		return errors.New("expected a GitHub HTTPS source pinned to a full commit")
	}
	repo := strings.TrimSuffix(parts[2], ".git")
	sub := parts[4]
	if repo == "" || repo == "." || repo == ".." || sub != "" && (!fs.ValidPath(sub) || sub == ".") {
		return errors.New("invalid repository or subdirectory")
	}
	url := "https://codeload.github.com/" + parts[1] + "/" + repo + "/tar.gz/" + parts[3]
	body, err := download(ctx, url)
	if err != nil {
		return err
	}
	return errors.Join(unpack(plugin, sub, body), body.Close())
}

func download(ctx context.Context, url string) (io.ReadCloser, error) {
	client := http.Client{Timeout: 2 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return downloadWith(ctx, &client, url)
}

func downloadWith(ctx context.Context, client *http.Client, url string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, errors.Join(fmt.Errorf("GitHub returned status %d", resp.StatusCode), resp.Body.Close())
	}
	return resp.Body, nil
}

func unpack(plugin, sub string, r io.Reader) (retErr error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, gz.Close()) }()
	prefix := strings.TrimPrefix(sub+"/", "/")
	archive := tar.NewReader(gz)
	for {
		h, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(h.Name, "/")
		if !fs.ValidPath(name) || strings.ContainsAny(name, "\\:") {
			return errors.New("unsafe archive path")
		}
		_, rel, ok := strings.Cut(name, "/")
		if !ok || h.Typeflag == tar.TypeDir {
			continue
		}
		file, selected := strings.CutPrefix(rel, prefix)
		if !selected || ignoredPath(file) {
			continue
		}
		if h.Typeflag != tar.TypeReg || !filepath.IsLocal(file) {
			return fmt.Errorf("unsafe archive entry %q", name)
		}
		if err := save(filepath.Join(plugin, filepath.FromSlash(file)), h.FileInfo().Mode(), archive); err != nil {
			return err
		}
	}
}

func ignoredPath(file string) bool {
	for part := range strings.SplitSeq(file, "/") {
		if excluded(part) {
			return true
		}
	}
	return false
}
