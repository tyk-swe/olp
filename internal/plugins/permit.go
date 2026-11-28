package plugins

import (
	"encoding/json"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	pluginidentity "github.com/tyk-swe/olp/internal/domain/pluginidentity"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/management/contract"
	"github.com/tyk-swe/olp/plugin/abi"
)

// permitPurpose is the recent authentication permitting an unconfined plugin
// takes.
const permitPurpose = "plugin_permit"

// unconfinedTier returns the deployment's unconfined tier, or the problem
// every unconfined plugin path answers where the deployment enables none.
func (a *API) unconfinedTier() (*Unconfined, error) {
	if a.unconfined == nil {
		return nil, problem.Fail(http.StatusNotFound, "unconfined_plugins_disabled", "This deployment does not enable unconfined plugins. Only a deployment setting enables them.")
	}
	return a.unconfined, nil
}

// executables lists the executables in the unconfined plugin directory, which
// only an owner sees.
func (a *API) executables(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	tier, err := a.unconfinedTier()
	if err != nil {
		return httpkit.Reply{}, err
	}
	files, err := tier.Executables()
	if err != nil {
		return httpkit.Reply{}, problem.Fail(http.StatusServiceUnavailable, "unconfined_plugin_dir_unreadable", "OLP can't read the configured unconfined plugin directory.")
	}
	items := make([]contract.UnconfinedExecutable, 0, len(files))
	for _, file := range files {
		permitted, err := isPermitted(r.Context(), a.server.Pool, file.Digest)
		if err != nil {
			return httpkit.Reply{}, err
		}
		items = append(items, contract.UnconfinedExecutable{Name: file.Name, Digest: file.Digest, SizeBytes: file.Size, Permitted: permitted})
	}
	return httpkit.OK(contract.UnconfinedExecutableListResponse{Items: items}), nil
}

// review runs an executable to read its manifest, for an owner to review.
func (a *API) review(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	tier, err := a.unconfinedTier()
	if err != nil {
		return httpkit.Reply{}, err
	}
	file, manifest, err := tier.Inspect(r.Context(), r.PathValue("executable"))
	if err != nil {
		return httpkit.Reply{}, pluginProblem(err)
	}
	permitted, err := isPermitted(r.Context(), a.server.Pool, file.Digest)
	if err != nil {
		return httpkit.Reply{}, err
	}
	var declared contract.PluginManifest
	if err = remarshal(manifest, &declared); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(contract.UnconfinedExecutableReview{Name: file.Name, Digest: file.Digest, SizeBytes: file.Size, Permitted: permitted, AbiVersion: abi.Version, Manifest: declared}), nil
}

// permit makes an executable an unconfined plugin, pinnable by its digest.
// It runs with native privileges, so the owner acknowledges that and has
// reauthenticated for it.
func (a *API) permit(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var input contract.UnconfinedPluginPermitRequest
	if err := httpkit.Decode(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	// The route authorizes before running anything.
	tier, err := a.unconfinedTier()
	if err != nil {
		return httpkit.Reply{}, err
	}
	if !pluginidentity.ValidDigest(input.Digest) {
		return httpkit.Reply{}, problem.Invalid("digest", "Name the executable by the lowercase hexadecimal SHA-256 digest you reviewed.")
	}
	if !input.AcknowledgeRisk {
		return httpkit.Reply{}, problem.Invalid("acknowledge_risk", "Acknowledge that an unconfined plugin runs with the privileges of OLP's processes, outside every confinement.")
	}
	file, manifest, err := tier.Inspect(r.Context(), r.PathValue("executable"))
	if err != nil {
		return httpkit.Reply{}, pluginProblem(err)
	}
	if file.Digest != input.Digest {
		return httpkit.Reply{}, problem.Fail(http.StatusConflict, CodeExecutableChanged, "The executable changed since you reviewed it. Review it again.")
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Transact(a.server, r, access.Unlocked, func(tx pgx.Tx, p authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		if err := a.server.ConsumeRecent(r, tx, p, permitPurpose, ""); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		installed, count, err := countPluginsWithDigest(r.Context(), tx, file.Digest)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if installed > 0 {
			return httpkit.Reply{}, access.Event{}, problem.Fail(http.StatusConflict, "plugin_permitted", "An owner already permitted this build of the executable.")
		}
		if count >= maxInstalled {
			return httpkit.Reply{}, access.Event{}, problem.Fail(http.StatusUnprocessableEntity, "plugin_limit", "An installation holds at most 64 plugin digests. Uninstall one first.")
		}
		if err = insertExecutable(r.Context(), tx, file, data, p.ID); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		plugin, err := loadPlugin(r.Context(), tx, file.Digest)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Reply{Status: http.StatusCreated, Body: plugin, ETag: plugin.Etag.String(), Location: "/api/v1/plugins/" + file.Digest}, access.Event{Action: "plugin.permit", Resource: "plugin", ID: file.Digest}, nil
	})
}

// remarshal converts a value to its contract type through JSON.
func remarshal(value, into any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, into)
}
