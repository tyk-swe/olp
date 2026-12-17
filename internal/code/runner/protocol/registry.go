package protocol

import (
	"encoding/json"
	"errors"
	"io"
)

const (
	CommunityPluginsCommit = "be2f1e1d15ab633a78144cf2922a3e4ad58a30b0"
	CommunityPluginsRepo   = "magpie-community/plugins"
	CommunityRegistryURL   = "https://raw.githubusercontent.com/" + CommunityPluginsRepo + "/" + CommunityPluginsCommit + "/registry.json"
	registryDigest         = "041d11c93778c268ead1944476961021e281e970448a939891028efbcc0c9134"
)

type RegistryEntry struct {
	Package, Name, Kind string
	Summary             struct{ En string }
	Providers           []string
}

type Registry []RegistryEntry

func (entries Registry) Packages() []string {
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Package
	}
	return names
}

func ParseCommunityRegistry(r io.Reader) (Registry, error) { return providers(r, registryDigest) }

func providers(r io.Reader, digest string) (Registry, error) {
	data, err := io.ReadAll(io.LimitReader(r, (8<<20)+1))
	if err != nil || len(data) > 8<<20 || Digest(data) != digest {
		return nil, errors.New("cannot verify community registry")
	}
	var entries struct {
		Plugins Registry
	}
	if json.Unmarshal(data, &entries) != nil {
		return nil, errors.New("invalid community registry")
	}
	items := make(Registry, 0, len(entries.Plugins))
	for _, entry := range entries.Plugins {
		if entry.Kind == "" || entry.Kind == "provider" {
			items = append(items, entry)
		}
	}
	return items, nil
}
