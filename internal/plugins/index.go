package plugins

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/management/contract"
	"github.com/tyk-swe/olp/internal/plugins/pluginindex"
)

// index lists the reviewed plugins with whether each reviewed digest is
// installed and approved here. It installs nothing: the digest of a module an
// owner uploads is what ties it to an index entry.
func (a *API) index(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	if a.pluginIndex == nil {
		return httpkit.Reply{}, problem.Fail(503, "plugin_index_unavailable", "This process holds no verified plugin index.")
	}
	var digests []string
	for _, plugin := range a.pluginIndex.Index.Plugins {
		for _, release := range plugin.Releases {
			digests = append(digests, release.Digest)
		}
	}
	approved, err := approvalsByDigest(r.Context(), a.server.Pool, digests)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(indexResponse(a.pluginIndex, approved)), nil
}

func indexResponse(signed *pluginindex.Signed, approved map[string]bool) contract.PluginIndexResponse {
	response := contract.PluginIndexResponse{PublishedAt: signed.Index.PublishedAt, Sha256: signed.SHA256, KeyId: signed.KeyID, Items: []contract.PluginIndexEntry{}}
	for _, plugin := range signed.Index.Plugins {
		entry := contract.PluginIndexEntry{Name: plugin.Name, Description: plugin.Description, Maintainer: plugin.Maintainer, DocumentationUrl: plugin.DocumentationURL,
			Repository: plugin.Repository, Path: plugin.Path, Releases: []contract.PluginIndexRelease{}}
		for _, release := range plugin.Releases {
			isApproved, installed := approved[release.Digest]
			entry.Releases = append(entry.Releases, contract.PluginIndexRelease{Version: release.Version, Digest: release.Digest, AbiVersion: int32(release.ABIVersion), SizeBytes: release.SizeBytes,
				Origins: release.Origins, Profiles: release.Profiles, Commit: release.Commit, ReviewedAt: release.ReviewedAt, Installed: installed, Approved: isApproved})
		}
		response.Items = append(response.Items, entry)
	}
	return response
}
