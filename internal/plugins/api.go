package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	pluginidentity "github.com/tyk-swe/olp/internal/domain/pluginidentity"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/management/contract"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/plugins/pluginindex"
)

const maxModuleBytes = 32 << 20

const maxInstalled = 64

type API struct {
	server       *access.Server
	runtime      *Runtime
	host         *Host
	unconfined   *Unconfined
	pluginIndex  *pluginindex.Signed
	retireGrants func(context.Context, pgx.Tx, string) ([]string, error)
}

func NewAPI(server *access.Server, runtime *Runtime, host *Host, unconfined *Unconfined, pluginIndex *pluginindex.Signed, retireGrants func(context.Context, pgx.Tx, string) ([]string, error)) *API {
	return &API{server: server, runtime: runtime, host: host, unconfined: unconfined, pluginIndex: pluginIndex, retireGrants: retireGrants}
}

func (a *API) Register(mux *http.ServeMux) {
	a.server.Route(mux, "GET /api/v1/plugins", a.list)
	a.server.Route(mux, "GET /api/v1/plugin-index", a.index)
	// Instantiating a module to read its manifest can take seconds.
	a.server.Route(mux, "POST /api/v1/plugins", a.install, access.MaxBody(maxModuleBytes), access.Deadline(time.Minute))
	a.server.Route(mux, "GET /api/v1/plugins/{plugin_digest}", a.get)
	a.server.Route(mux, "POST /api/v1/plugins/{plugin_digest}/approve", a.approve)
	a.server.Route(mux, "DELETE /api/v1/plugins/{plugin_digest}", a.uninstall)
	a.server.Route(mux, "GET /api/v1/unconfined-plugins", a.executables)
	// Running an executable to read its manifest can take seconds, and runs
	// only for a caller that proved the session's CSRF token.
	a.server.Route(mux, "POST /api/v1/unconfined-plugins/{executable}/review", a.review, access.MaxBody(64<<10), access.Deadline(time.Minute))
	a.server.Route(mux, "POST /api/v1/unconfined-plugins/{executable}/permit", a.permit, access.MaxBody(64<<10), access.Deadline(time.Minute))
}

func (a *API) list(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	items, err := listPlugins(r.Context(), a.server.Pool, a.unconfined != nil)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(contract.PluginListResponse{Items: items, UnconfinedPluginsEnabled: a.unconfined != nil}), nil
}

func (a *API) get(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	digest, err := digestParam(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	plugin, err := a.load(r.Context(), a.server.Pool, digest)
	return httpkit.Detail(plugin, plugin.Etag.String()), err
}

func (a *API) load(ctx context.Context, q database.Queryer, digest string) (contract.Plugin, error) {
	plugin, err := loadPlugin(ctx, q, digest)
	if err == nil && !plugin.Executable.IsNull() && a.unconfined == nil {
		return contract.Plugin{}, pgx.ErrNoRows
	}
	return plugin, err
}

func (a *API) install(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	// The route authorizes before reading an upload of up to 32 MiB.
	if mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mediaType != "application/wasm" {
		return httpkit.Reply{}, problem.Fail(http.StatusUnsupportedMediaType, "unsupported_media_type", "Upload the plugin module as application/wasm.")
	}
	module, err := io.ReadAll(r.Body)
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
		return httpkit.Reply{}, problem.Fail(http.StatusRequestEntityTooLarge, "plugin_too_large", "A plugin module may be at most 32 MiB.")
	}
	if err != nil {
		return httpkit.Reply{}, err
	}
	sum := sha256.Sum256(module)
	digest := hex.EncodeToString(sum[:])
	if installed, err := loadPlugin(r.Context(), a.server.Pool, digest); !errors.Is(err, pgx.ErrNoRows) {
		return httpkit.Detail(installed, installed.Etag.String()), err
	}
	manifest, err := a.runtime.Inspect(r.Context(), module)
	if err != nil {
		return httpkit.Reply{}, pluginProblem(err)
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Transact(a.server, r, access.Unlocked, func(tx pgx.Tx, p authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		count, err := countPlugins(r.Context(), tx)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if count >= maxInstalled {
			return httpkit.Reply{}, access.Event{}, problem.Fail(http.StatusUnprocessableEntity, "plugin_limit", "An installation holds at most 64 plugin digests. Uninstall one first.")
		}
		added, err := insertModule(r.Context(), tx, newModule{digest: digest, manifest: data, module: module, installedBy: p.ID})
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		installed, err := loadPlugin(r.Context(), tx, digest)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		reply := httpkit.Reply{Status: http.StatusOK, Body: installed, ETag: installed.Etag.String(), Location: "/api/v1/plugins/" + digest}
		if !added {
			return reply, access.Event{}, nil
		}
		reply.Status = http.StatusCreated
		return reply, access.Event{Action: "plugin.install", Resource: "plugin", ID: digest}, nil
	})
}

func (a *API) approve(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	digest, err := digestParam(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	var input contract.PluginApprovalRequest
	if err = httpkit.Decode(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	reply, err := access.Transact(a.server, r, a.matched(r, digest), func(tx pgx.Tx, p authz.Principal, plugin contract.Plugin) (httpkit.Reply, access.Event, error) {
		if !plugin.ApprovedAt.IsNull() {
			return httpkit.Reply{}, access.Event{}, problem.Fail(http.StatusConflict, "plugin_approved", "An owner already approved this plugin.")
		}
		if !slices.Equal(slices.Sorted(slices.Values(input.Origins)), slices.Sorted(slices.Values(plugin.Manifest.Origins))) {
			return httpkit.Reply{}, access.Event{}, &problem.Problem{Status: http.StatusUnprocessableEntity, Code: "plugin_origins_mismatch", Field: "origins",
				Detail: "Approve exactly the origins the plugin declares; review them again."}
		}
		if err := markApproved(r.Context(), tx, digest, p.ID); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		approved, err := loadPlugin(r.Context(), tx, digest)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Detail(approved, approved.Etag.String()), access.Event{Action: "plugin.approve", Resource: "plugin", ID: digest}, nil
	})
	if err == nil {
		a.host.Prepare(digest)
	}
	return reply, err
}

func (a *API) uninstall(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	digest, err := digestParam(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	reply, err := access.Transact(a.server, r, a.matched(r, digest), func(tx pgx.Tx, p authz.Principal, _ contract.Plugin) (httpkit.Reply, access.Event, error) {
		return a.remove(r, tx, p, digest)
	})
	if err == nil {
		// The plugin's cached code here stops; every other replica's copy is
		// evicted when its next usability recheck observes the removal.
		a.host.Evict(digest)
	}
	return reply, err
}

func (a *API) matched(r *http.Request, digest string) func(pgx.Tx, authz.Principal) (contract.Plugin, error) {
	return func(tx pgx.Tx, _ authz.Principal) (contract.Plugin, error) {
		plugin, err := a.load(r.Context(), tx, digest)
		if err != nil {
			return contract.Plugin{}, err
		}
		return plugin, httpkit.Match(r, plugin.Etag.String())
	}
}

func (a *API) remove(r *http.Request, tx pgx.Tx, p authz.Principal, digest string) (httpkit.Reply, access.Event, error) {
	// Configuration writes hold the same installation lock, so no revision can pin
	// the plugin between this check and the delete.
	pinning, err := pinningResources(r.Context(), tx, digest)
	if err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	if len(pinning) > 0 {
		return httpkit.Reply{}, access.Event{}, problem.Fail(http.StatusConflict, CodePinned, "A draft or published revision of "+pinning+" pins this plugin. Keep this plugin installed while those revisions exist.")
	}
	if a.retireGrants == nil {
		return httpkit.Reply{}, access.Event{}, errors.New("grant retirement callback is not configured")
	}
	retired, err := a.retireGrants(r.Context(), tx, digest)
	if err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	for _, credentialID := range retired {
		if err = access.Audit(r.Context(), tx, r, p.Actor(), "provider.grant.retire", "provider_credential", credentialID, "success"); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
	}
	if len(retired) > 0 {
		if _, err = access.AdvanceAuthority(r.Context(), tx); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
	}
	if err = deletePlugin(r.Context(), tx, digest); err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	return httpkit.Reply{Status: http.StatusNoContent}, access.Event{Action: "plugin.uninstall", Resource: "plugin", ID: digest}, nil
}

func pluginProblem(err error) error {
	refusal, ok := errors.AsType[*Error](err)
	if !ok {
		return err
	}
	status := http.StatusUnprocessableEntity
	switch refusal.Code {
	case CodeExecutableUnknown:
		status = http.StatusNotFound
	case CodeExecutableChanged:
		status = http.StatusConflict
	}
	return &problem.Problem{Status: status, Code: refusal.Code, Detail: refusal.Message, Field: refusal.Field}
}

func digestParam(r *http.Request) (string, error) {
	digest := r.PathValue("plugin_digest")
	if !pluginidentity.ValidDigest(digest) {
		return "", problem.Fail(http.StatusBadRequest, "invalid_identifier", "Identify the plugin by the lowercase hexadecimal SHA-256 digest of its module.")
	}
	return digest, nil
}
