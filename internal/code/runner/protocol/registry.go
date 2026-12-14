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

func ParseCommunityRegistry(r io.Reader) ([]string, error) { return providers(r, registryDigest) }

func providers(r io.Reader, digest string) ([]string, error) {
	data, err := io.ReadAll(io.LimitReader(r, (8<<20)+1))
	if err != nil || len(data) > 8<<20 || Digest(data) != digest {
		return nil, errors.New("cannot verify community registry")
	}
	var entries struct {
		Plugins []struct{ Package, Kind string }
	}
	if json.Unmarshal(data, &entries) != nil {
		return nil, errors.New("invalid community registry")
	}
	names := []string{}
	for _, entry := range entries.Plugins {
		if entry.Kind == "" || entry.Kind == "provider" {
			names = append(names, entry.Package)
		}
	}
	return names, nil
}
