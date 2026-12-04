package pluginindex

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	pluginidentity "github.com/tyk-swe/olp/internal/domain/pluginidentity"
	"github.com/tyk-swe/olp/internal/signing"
)

const APIVersion = "openllmproxy.dev/plugin-index/v1"

const MaxBytes = 1 << 20

type Index struct {
	APIVersion  string    `json:"api_version"`
	PublishedAt time.Time `json:"published_at"`
	Plugins     []Plugin  `json:"plugins"`
}

type Plugin struct {
	Name             string    `json:"name"`
	Description      string    `json:"description"`
	Maintainer       string    `json:"maintainer"`
	DocumentationURL string    `json:"documentation_url"`
	Repository       string    `json:"repository"`
	Path             string    `json:"path"`
	Releases         []Release `json:"releases"`
}

type Release struct {
	Version    string    `json:"version"`
	Digest     string    `json:"digest"`
	ABIVersion int       `json:"abi_version"`
	SizeBytes  int64     `json:"size_bytes"`
	Origins    []string  `json:"origins"`
	Profiles   []string  `json:"profiles"`
	Commit     string    `json:"commit"`
	ReviewedAt time.Time `json:"reviewed_at"`
}

var (
	pluginName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)
	commitHex  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	version    = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+-]{0,63}$`)
)

func Decode(document []byte) (*Index, error) {
	index, err := signing.DecodeDocument[Index](document, "the plugin index", APIVersion, MaxBytes)
	if err != nil {
		return nil, err
	}
	return &index, nil
}

func (x *Index) Validate() error {
	if x.APIVersion != APIVersion || x.PublishedAt.IsZero() {
		return errors.New("the plugin index needs its format version and a publication time")
	}
	names, digests := map[string]bool{}, map[string]bool{}
	for _, p := range x.Plugins {
		if !pluginName.MatchString(p.Name) || names[p.Name] || p.Description == "" || p.Maintainer == "" || p.Path == "" || strings.Contains(p.Path, "..") {
			return fmt.Errorf("plugin %q is malformed or repeated", p.Name)
		}
		names[p.Name] = true
		for _, link := range []string{p.DocumentationURL, p.Repository} {
			if u, err := url.Parse(link); err != nil || u.Scheme != "https" || u.Host == "" {
				return fmt.Errorf("plugin %s needs HTTPS documentation and repository URLs", p.Name)
			}
		}
		if len(p.Releases) == 0 {
			return fmt.Errorf("plugin %s has no reviewed release", p.Name)
		}
		for _, r := range p.Releases {
			if !version.MatchString(r.Version) || !pluginidentity.ValidDigest(r.Digest) || digests[r.Digest] || r.ABIVersion < 1 || r.SizeBytes < 1 || !commitHex.MatchString(r.Commit) || r.ReviewedAt.IsZero() || r.ReviewedAt.After(x.PublishedAt) {
				return fmt.Errorf("plugin %s release %q is malformed or repeats a digest", p.Name, r.Version)
			}
			digests[r.Digest] = true
			if len(r.Origins) == 0 || len(r.Profiles) == 0 {
				return fmt.Errorf("plugin %s release %s declares no origins or profiles", p.Name, r.Version)
			}
		}
	}
	return nil
}

func Encode(x *Index) ([]byte, error) {
	normalized := *x
	normalized.PublishedAt = x.PublishedAt.UTC().Truncate(time.Second)
	normalized.Plugins = slices.Clone(x.Plugins)
	for i := range normalized.Plugins {
		p := &normalized.Plugins[i]
		p.Releases = slices.Clone(p.Releases)
		for j := range p.Releases {
			r := &p.Releases[j]
			r.Origins, r.Profiles = sorted(r.Origins), sorted(r.Profiles)
			r.ReviewedAt = r.ReviewedAt.UTC().Truncate(time.Second)
		}
		slices.SortStableFunc(p.Releases, func(a, b Release) int { return b.ReviewedAt.Compare(a.ReviewedAt) })
	}
	slices.SortFunc(normalized.Plugins, func(a, b Plugin) int { return strings.Compare(a.Name, b.Name) })
	return signing.EncodeDocument(normalized)
}

func Format(document []byte) ([]byte, error) {
	x, err := Decode(document)
	if err != nil {
		return nil, err
	}
	if err := x.Validate(); err != nil {
		return nil, err
	}
	return Encode(x)
}

func sorted(values []string) []string {
	out := slices.Clone(values)
	slices.Sort(out)
	return slices.Compact(out)
}

type Signed struct {
	Index  *Index
	SHA256 string
	KeyID  string
}

func Load(document, signature []byte, keys signing.Keyring) (*Signed, error) {
	keyID, err := keys.Verify(document, signature)
	if err != nil {
		return nil, fmt.Errorf("plugin index signature: %w", err)
	}
	x, err := Decode(document)
	if err != nil {
		return nil, err
	}
	if err := x.Validate(); err != nil {
		return nil, fmt.Errorf("plugin index: %w", err)
	}
	digest := sha256.Sum256(document)
	return &Signed{Index: x, SHA256: hex.EncodeToString(digest[:]), KeyID: keyID}, nil
}

var (
	//go:embed index.json
	document []byte
	//go:embed index.json.sig
	signature []byte
)

var Embedded = sync.OnceValues(func() (*Signed, error) {
	keys, err := signing.Trusted()
	if err != nil {
		return nil, err
	}
	return Load(document, signature, keys)
})
