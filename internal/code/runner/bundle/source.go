package bundle

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/code/runner/protocol"
)

func populate(ctx context.Context, work, plugin, source string) (string, error) {
	switch {
	case strings.HasPrefix(source, "community:"):
		return community(ctx, work, plugin, strings.TrimPrefix(source, "community:"))
	case strings.HasPrefix(source, "npm:"):
		return source, pack(ctx, work, plugin, strings.TrimPrefix(source, "npm:"))
	case strings.HasPrefix(source, "git+"), strings.HasPrefix(source, "https://"):
		return source, gitPackage(ctx, work, plugin, source)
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
	if !info.Mode().IsRegular() || excluded(name) {
		return errors.New("unsafe plugin source")
	}
	f, err := os.Open(source)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	switch filepath.Ext(name) {
	case ".tgz":
		return unpackFiles(plugin, f, func(name string) (string, bool) { return strings.TrimPrefix(name, "package/"), true })
	case ".js", ".ts", ".mjs":
	default:
		return errors.New("expected a package directory or TGZ, JS, MJS or TS file")
	}
	if err := save(filepath.Join(plugin, name), info.Mode(), f); err != nil {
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

var gitSource = regexp.MustCompile(`^(?:git\+)?(https://[a-zA-Z0-9.-]+(?::[0-9]+)?/([a-zA-Z0-9_./-]+))#([a-zA-Z0-9_][a-zA-Z0-9_./+-]*)(?::([a-zA-Z0-9_./-]+))?$`)

func gitPackage(ctx context.Context, work, plugin, source string) error {
	parts := gitSource.FindStringSubmatch(source)
	if parts == nil || !fs.ValidPath(parts[2]) || parts[2] == "." || !fs.ValidPath(parts[3]) || strings.Contains(parts[3], "..") {
		return errors.New("expected an HTTPS repository with a commit, branch or tag")
	}
	sub := parts[4]
	if sub != "" && (!fs.ValidPath(sub) || sub == ".") {
		return errors.New("invalid repository subdirectory")
	}
	repo := filepath.Join(work, "source.git")
	archivePath := filepath.Join(work, "source.tar.gz")
	bounded, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	for _, args := range [][]string{
		{"init", "--bare", repo},
		{"-C", repo, "fetch", "--depth=1", "--no-tags", "--", parts[1], parts[3]},
		{"-C", repo, "archive", "--format=tar.gz", "--prefix=source/", "--output=" + archivePath, "FETCH_HEAD"},
	} {
		cmd := exec.CommandContext(bounded, "git", args...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + work, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=https"}
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("prepare git source: %w", errors.Join(bounded.Err(), err))
		}
	}
	body, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	return errors.Join(unpack(plugin, sub, body), body.Close())
}

func download(ctx context.Context, url string) (io.ReadCloser, error) {
	client := http.Client{Timeout: 2 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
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

func unpack(plugin, sub string, r io.Reader) error {
	prefix := strings.TrimPrefix(sub+"/", "/")
	return unpackFiles(plugin, r, func(name string) (string, bool) {
		_, rel, ok := strings.Cut(name, "/")
		if !ok {
			return "", false
		}
		return strings.CutPrefix(rel, prefix)
	})
}

func unpackFiles(plugin string, r io.Reader, selectFile func(string) (string, bool)) (retErr error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, gz.Close()) }()

	archive := tar.NewReader(gz)
	for {
		h, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name := strings.TrimPrefix(strings.TrimSuffix(h.Name, "/"), "./")
		if !fs.ValidPath(name) || strings.ContainsAny(name, "\\:") {
			return errors.New("unsafe archive path")
		}
		if h.Typeflag == tar.TypeDir {
			continue
		}
		file, selected := selectFile(name)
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

func DownloadVerified(ctx context.Context, url string, limit int64, digest string) ([]byte, error) {
	body, err := download(ctx, url)
	if err != nil {
		return nil, err
	}
	data, readErr := io.ReadAll(io.LimitReader(body, limit+1))
	if err := errors.Join(readErr, body.Close()); err != nil {
		return nil, err
	}
	if int64(len(data)) > limit || protocol.Digest(data) != digest {
		return nil, fmt.Errorf("cannot verify %s", url)
	}
	return data, nil
}

const pluginsSource = "git+https://github.com/" + protocol.CommunityPluginsRepo + "#" + protocol.CommunityPluginsCommit

func Registry(ctx context.Context) ([]string, error) {
	body, err := download(ctx, protocol.CommunityRegistryURL)
	if err != nil {
		return nil, reason("cannot download community registry")
	}
	entries, err := protocol.ParseCommunityRegistry(body)
	return entries.Packages(), errors.Join(err, body.Close())
}

func registrySource(names []string, name string) (string, error) {
	if !slices.Contains(names, name) {
		return "", reason("provider not found in community registry")
	}
	if strings.HasPrefix(name, "@magpie-community/") {
		return pluginsSource, nil
	}
	return "npm:" + name, nil
}

func community(ctx context.Context, work, plugin, name string) (string, error) {
	names, err := Registry(ctx)
	if err != nil {
		return "", err
	}
	source, err := registrySource(names, name)
	if err != nil {
		return "", err
	}
	if spec, ok := strings.CutPrefix(source, "npm:"); ok {
		return source, pack(ctx, work, plugin, spec)
	}
	body, err := download(ctx, "https://codeload.github.com/"+protocol.CommunityPluginsRepo+"/tar.gz/"+protocol.CommunityPluginsCommit)
	if err != nil {
		return "", reason("cannot download pinned community archive")
	}
	origin, err := extractProvider(work, plugin, name, body)
	return origin, errors.Join(err, body.Close())
}

func extractProvider(work, plugin, name string, body io.Reader) (string, error) {
	limited := &io.LimitedReader{R: body, N: (64 << 20) + 1}
	packages := filepath.Join(work, "packages")
	if err := unpack(packages, "packages", limited); err != nil {
		return "", err
	}
	if limited.N == 0 {
		return "", reason("oversized community archive")
	}
	dirs, err := os.ReadDir(packages)
	if err != nil {
		return "", err
	}
	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}
		root := filepath.Join(packages, dir.Name())
		data, err := os.ReadFile(filepath.Join(root, "package.json"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		var pkg struct{ Name string }
		if err := json.Unmarshal(data, &pkg); err != nil {
			return "", err
		}
		if pkg.Name == name {
			if err := os.Remove(plugin); err != nil {
				return "", err
			}
			return pluginsSource + ":packages/" + dir.Name(), os.Rename(root, plugin)
		}
	}
	return "", reason("provider missing from pinned community archive")
}
