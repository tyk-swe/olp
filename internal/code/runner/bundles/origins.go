package bundles

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"

	"github.com/tyk-swe/olp/internal/code/runner/protocol"
)

type ProviderEndpoints struct {
	API       string
	ModelURLs []string
}

const maxHints = 256

var httpsOrigin = regexp.MustCompile("(?i)\\bhttps://[^/?#\\s\"`'<>]+")

func DetectOriginHints(ctx context.Context, dir string, providers []ProviderEndpoints) ([]protocol.SuggestedOrigin, error) {
	hints := []protocol.SuggestedOrigin{}
	seen := make(map[string]bool)
	add := func(raw, reason, confidence string) {
		u, err := url.Parse(raw)
		if err != nil || u.User != nil || u.Scheme != "https" || u.Host == "" {
			return
		}
		host := strings.ToLower(u.Hostname())
		if confidence == "low" && ignoredHost(host) {
			return
		}
		origin := "https://" + strings.TrimSuffix(strings.ToLower(u.Host), ":443")
		if seen[origin] {
			return
		}
		if _, err := protocol.ParseOrigin(origin); err != nil {
			return
		}
		seen[origin] = true
		hints = append(hints, protocol.SuggestedOrigin{Origin: origin, Reason: reason, Confidence: confidence})
	}
	for _, p := range providers {
		add(p.API, "Provider API", "high")
		for _, endpoint := range p.ModelURLs {
			add(endpoint, "Model endpoint", "high")
		}
	}
	walkErr := scanPackage(ctx, dir, func(raw string) bool {
		if len(hints) >= maxHints {
			return false
		}
		add(raw, "Package source", "low")
		return true
	})
	return hints, walkErr
}

func scanPackage(ctx context.Context, dir string, visit func(string) bool) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	remaining := int64(8 << 20)
	entries := 4096
	return fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entries == 0 || remaining == 0 {
			return fs.SkipAll
		}
		entries--
		if d.IsDir() && (d.Name() == "node_modules" || d.Name() == ".git") {
			return fs.SkipDir
		}
		if !d.Type().IsRegular() {
			return nil
		}
		switch strings.ToLower(path.Ext(name)) {
		case ".js", ".mjs", ".ts", ".json":
		default:
			return nil
		}
		f, err := root.Open(name)
		if err != nil {
			return err
		}
		data, readErr := io.ReadAll(io.LimitReader(f, min(remaining, 1<<20)))
		if err := errors.Join(readErr, f.Close()); err != nil {
			return err
		}
		remaining -= int64(len(data))
		for _, match := range httpsOrigin.FindAll(data, maxHints) {
			if !visit(string(match)) {
				return fs.SkipAll
			}
		}
		return nil
	})
}

func ignoredHost(host string) bool {
	switch host {
	case "github.com", "www.github.com", "raw.githubusercontent.com", "gitlab.com",
		"www.w3.org", "w3.org", "json-schema.org", "schemastore.org",
		"www.npmjs.com", "npmjs.com", "npmjs.org", "www.typescriptlang.org", "developer.mozilla.org":
		return true
	}
	prefix, _, _ := strings.Cut(host, ".")
	switch prefix {
	case "docs", "doc", "schema", "schemas", "registry":
		return true
	}
	return strings.HasSuffix(host, ".schemastore.org")
}
