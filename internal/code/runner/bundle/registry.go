package bundle

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"slices"
	"strings"
)

const (
	pluginsCommit  = "be2f1e1d15ab633a78144cf2922a3e4ad58a30b0"
	pluginsRepo    = "magpie-community/plugins"
	pluginsSource  = "git+https://github.com/" + pluginsRepo + "#" + pluginsCommit
	registryDigest = "041d11c93778c268ead1944476961021e281e970448a939891028efbcc0c9134"
)

func Registry(ctx context.Context) ([]string, error) {
	return providerList(ctx, download)
}

func RegistryWith(ctx context.Context, client *http.Client) ([]string, error) {
	return providerList(ctx, func(ctx context.Context, url string) (io.ReadCloser, error) { return downloadWith(ctx, client, url) })
}

func providerList(ctx context.Context, fetch func(context.Context, string) (io.ReadCloser, error)) ([]string, error) {
	body, err := fetch(ctx, "https://raw.githubusercontent.com/"+pluginsRepo+"/"+pluginsCommit+"/registry.json")
	if err != nil {
		return nil, reason("cannot download community registry")
	}
	names, err := providers(body, registryDigest)
	return names, errors.Join(err, body.Close())
}

func providers(r io.Reader, digest string) ([]string, error) {
	data, err := io.ReadAll(io.LimitReader(r, (8<<20)+1))
	if err != nil || len(data) > 8<<20 || fmt.Sprintf("%x", sha256.Sum256(data)) != digest {
		return nil, reason("cannot verify community registry")
	}
	var entries struct {
		Plugins []struct{ Package, Kind string }
	}
	if json.Unmarshal(data, &entries) != nil {
		return nil, reason("invalid community registry")
	}
	names := []string{}
	for _, entry := range entries.Plugins {
		if entry.Kind == "" || entry.Kind == "provider" {
			names = append(names, entry.Package)
		}
	}
	return names, nil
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
	body, err := download(ctx, "https://codeload.github.com/"+pluginsRepo+"/tar.gz/"+pluginsCommit)
	if err != nil {
		return "", reason("cannot download pinned community archive")
	}
	origin, err := extractProvider(work, plugin, name, body)
	return origin, errors.Join(err, body.Close())
}

func extractProvider(work, plugin, name string, body io.Reader) (origin string, retErr error) {
	f, err := os.CreateTemp(work, "plugins-")
	if err != nil {
		return "", err
	}
	defer func() { retErr = errors.Join(retErr, f.Close()) }()
	const limit = 64 << 20
	if n, err := io.Copy(f, io.LimitReader(body, limit+1)); err != nil || n > limit {
		return "", reason("incomplete or oversized community archive")
	}
	sub, err := providerDir(io.NewSectionReader(f, 0, limit), name)
	if err != nil {
		return "", err
	}
	return pluginsSource + ":" + sub, unpack(plugin, sub, io.NewSectionReader(f, 0, limit))
}

func providerDir(r io.Reader, name string) (dir string, retErr error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return "", err
	}
	defer func() { retErr = errors.Join(retErr, gz.Close()) }()
	archive := tar.NewReader(gz)
	for {
		h, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return "", reason("provider missing from pinned community archive")
		}
		if err != nil {
			return "", err
		}
		_, rel, _ := strings.Cut(h.Name, "/")
		if match, _ := path.Match("packages/*/package.json", rel); !match || h.Typeflag != tar.TypeReg {
			continue
		}
		var pkg struct{ Name string }
		if err := json.NewDecoder(io.LimitReader(archive, 1<<20)).Decode(&pkg); err != nil {
			return "", err
		}
		if pkg.Name == name {
			return strings.TrimSuffix(rel, "/package.json"), nil
		}
	}
}
