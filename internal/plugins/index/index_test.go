package index

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/platform/signing"
)

func sampleIndex() *Index {
	at := time.Unix(12345, 789).In(time.FixedZone("east", 3600))
	release := Release{
		Version:    "1.0",
		ABIVersion: 1,
		SizeBytes:  10,
		Commit:     strings.Repeat("a", 40),
		Digest:     strings.Repeat("a", 64),
		ReviewedAt: at,
		Origins:    []string{"https://z.test", "https://a.test", "https://z.test"},
		Profiles:   []string{"b", "a", "b"},
	}
	older := release
	older.Digest = strings.Repeat("b", 64)
	older.ReviewedAt = at.Add(-time.Hour)
	p := Plugin{
		Name:             "sample",
		Path:             "plugin/sample",
		Description:      "example",
		Maintainer:       "team",
		DocumentationURL: "https://docs.test",
		Repository:       "https://repo.test",
		Releases:         []Release{older, release},
	}
	return &Index{APIVersion: APIVersion, PublishedAt: at, Plugins: []Plugin{p}}
}

func TestCanonicalSignedIndex(t *testing.T) {
	t.Parallel()
	x := sampleIndex()
	data, err := Encode(x)
	if err != nil {
		t.Fatal(err)
	}
	formatted, err := Format(data)
	if err != nil || !bytes.Equal(data, formatted) {
		t.Fatal("unstable encoding", err)
	}
	if x.Plugins[0].Releases[0].ReviewedAt.After(x.Plugins[0].Releases[1].ReviewedAt) || len(x.Plugins[0].Releases[0].Profiles) != 3 {
		t.Fatal("encoding changed caller data")
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := signing.NewKeyring(signing.Key{ID: "test", Public: pub})
	if err != nil {
		t.Fatal(err)
	}
	sig, err := signing.Sign(nil, "test", key, data)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(data, sig, keys)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.KeyID != "test" || loaded.SHA256 != fmt.Sprintf("%x", sha256.Sum256(data)) ||
		!loaded.Index.PublishedAt.Equal(x.PublishedAt.Truncate(time.Second)) {
		t.Fatal(loaded)
	}
	releases := loaded.Index.Plugins[0].Releases
	if len(releases) != 2 || !releases[0].ReviewedAt.After(releases[1].ReviewedAt) ||
		!slices.Equal(releases[0].Profiles, []string{"a", "b"}) ||
		!slices.Equal(releases[0].Origins, []string{"https://a.test", "https://z.test"}) {
		t.Fatal(releases)
	}
	if _, err := Load(append(data, ' '), sig, keys); err == nil {
		t.Error("accepted changed bytes")
	}
}

func TestInvalidIndex(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*Index){
		"version":    func(x *Index) { x.APIVersion = "future" },
		"duplicate":  func(x *Index) { x.Plugins = append(x.Plugins, x.Plugins[0]) },
		"path":       func(x *Index) { x.Plugins[0].Path = "../outside" },
		"repository": func(x *Index) { x.Plugins[0].Repository = "http://repo.test" },
		"empty":      func(x *Index) { x.Plugins[0].Releases = nil },
		"digest":     func(x *Index) { x.Plugins[0].Releases[0].Digest = x.Plugins[0].Releases[1].Digest },
		"commit":     func(x *Index) { x.Plugins[0].Releases[0].Commit = "main" },
		"review":     func(x *Index) { x.Plugins[0].Releases[0].ReviewedAt = x.PublishedAt.Add(time.Second) },
		"origins":    func(x *Index) { x.Plugins[0].Releases[0].Origins = nil },
		"profiles":   func(x *Index) { x.Plugins[0].Releases[0].Profiles = nil },
	} {
		x := sampleIndex()
		change(x)
		data, err := Encode(x)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Format(data); err == nil {
			t.Error(name)
		}
	}
}
