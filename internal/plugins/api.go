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

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/oapi-codegen/nullable"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	pluginidentity "github.com/tyk-swe/olp/internal/domain/pluginidentity"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/management/contract"
	"github.com/tyk-swe/olp/internal/plugins/pluginindex"
	"github.com/tyk-swe/olp/plugin/abi"
)

const (
	maxModuleBytes = 32 << 20
	maxInstalled   = 64
)

type API struct {
	server       *access.Server
	runtime      *Runtime
	host         *Host
	pluginIndex  *pluginindex.Signed
	retireGrants func(context.Context, pgx.Tx, string) ([]string, error)
}

func NewAPI(server *access.Server, runtime *Runtime, host *Host, pluginIndex *pluginindex.Signed, retireGrants func(context.Context, pgx.Tx, string) ([]string, error)) *API {
	return &API{server: server, runtime: runtime, host: host, pluginIndex: pluginIndex, retireGrants: retireGrants}
}

func (a *API) Register(mux *http.ServeMux) {
	a.server.Route(mux, "GET /api/v1/plugins", a.list)
	a.server.Route(mux, "GET /api/v1/plugin-index", a.index)
	a.server.Route(mux, "POST /api/v1/plugins", a.install, access.MaxBody(maxModuleBytes), access.Deadline(time.Minute))
	a.server.Route(mux, "GET /api/v1/plugins/{plugin_digest}", a.get)
	a.server.Route(mux, "POST /api/v1/plugins/{plugin_digest}/approve", a.approve)
	a.server.Route(mux, "DELETE /api/v1/plugins/{plugin_digest}", a.uninstall)
}

func (a *API) list(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	records, err := listPlugins(r.Context(), a.server.Pool)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items := make([]contract.Plugin, 0, len(records))
	for _, rec := range records {
		item, err := toContract(rec)
		if err != nil {
			return httpkit.Reply{}, err
		}
		items = append(items, item)
	}
	return httpkit.OK(contract.PluginListResponse{Items: items}), nil
}

func (a *API) get(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	digest, err := digestParam(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	rec, err := loadPlugin(r.Context(), a.server.Pool, digest)
	if err != nil {
		return httpkit.Reply{}, err
	}
	item, err := toContract(rec)
	return httpkit.Detail(item, rec.ETag), err
}

func (a *API) install(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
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
	if existing, err := loadPlugin(r.Context(), a.server.Pool, digest); !errors.Is(err, pgx.ErrNoRows) {
		if err != nil {
			return httpkit.Reply{}, err
		}
		if existing.ABIVersion != abi.Version {
			return httpkit.Reply{}, unsupportedABI(existing.ABIVersion)
		}
		item, err := toContract(existing)
		return httpkit.Detail(item, existing.ETag), err
	}
	manifest, err := a.runtime.Inspect(r.Context(), module)
	if err != nil {
		return httpkit.Reply{}, err
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Transact(a.server, r, access.Unlocked, func(tx pgx.Tx, p authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		if existing, err := loadPlugin(r.Context(), tx, digest); !errors.Is(err, pgx.ErrNoRows) {
			if err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
			if existing.ABIVersion != abi.Version {
				return httpkit.Reply{}, access.Event{}, unsupportedABI(existing.ABIVersion)
			}
			item, err := toContract(existing)
			return httpkit.Reply{Status: http.StatusOK, Body: item, ETag: existing.ETag, Location: "/api/v1/plugins/" + digest}, access.Event{}, err
		}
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
		item, err := toContract(installed)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		reply := httpkit.Reply{Status: http.StatusOK, Body: item, ETag: installed.ETag, Location: "/api/v1/plugins/" + digest}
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
	reply, err := access.Transact(a.server, r, a.matched(r, digest), func(tx pgx.Tx, p authz.Principal, rec Record) (httpkit.Reply, access.Event, error) {
		if rec.ABIVersion != abi.Version {
			return httpkit.Reply{}, access.Event{}, unsupportedABI(rec.ABIVersion)
		}
		if rec.ApprovedAt != nil {
			return httpkit.Reply{}, access.Event{}, problem.Fail(http.StatusConflict, "plugin_approved", "An owner already approved this plugin.")
		}
		if !slices.Equal(slices.Sorted(slices.Values(input.Origins)), slices.Sorted(slices.Values(rec.Manifest.Origins))) {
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
		item, err := toContract(approved)
		return httpkit.Detail(item, approved.ETag), access.Event{Action: "plugin.approve", Resource: "plugin", ID: digest}, err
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
	reply, err := access.Transact(a.server, r, a.matched(r, digest), func(tx pgx.Tx, p authz.Principal, rec Record) (httpkit.Reply, access.Event, error) {
		return a.remove(r, tx, p, rec)
	})
	if err == nil {
		a.host.Evict(digest)
	}
	return reply, err
}

func (a *API) matched(r *http.Request, digest string) func(pgx.Tx, authz.Principal) (Record, error) {
	return func(tx pgx.Tx, _ authz.Principal) (Record, error) {
		rec, err := loadPlugin(r.Context(), tx, digest)
		if err != nil {
			return Record{}, err
		}
		return rec, httpkit.Match(r, rec.ETag)
	}
}

func (a *API) remove(r *http.Request, tx pgx.Tx, p authz.Principal, rec Record) (httpkit.Reply, access.Event, error) {
	digest := rec.Digest
	if rec.ABIVersion == abi.Version {
		pinning, err := pinningResources(r.Context(), tx, digest)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if len(pinning) > 0 {
			return httpkit.Reply{}, access.Event{}, problem.Fail(http.StatusConflict, CodePinned, "A draft or published revision of "+pinning+" pins this plugin. Keep this plugin installed while those revisions exist.")
		}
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

func toContract(rec Record) (contract.Plugin, error) {
	out := contract.Plugin{
		Digest:           rec.Digest,
		AbiVersion:       rec.ABIVersion,
		SizeBytes:        rec.SizeBytes,
		Etag:             uuid.MustParse(rec.ETag),
		InstalledBy:      uuid.MustParse(rec.InstalledBy),
		InstalledByEmail: rec.InstalledByEmail,
		InstalledAt:      rec.InstalledAt,
		ApprovedBy:       nullable.NewNullNullable[uuid.UUID](),
		ApprovedByEmail:  nullable.NewNullNullable[string](),
		ApprovedAt:       nullable.NewNullNullable[time.Time](),
	}
	if rec.ApprovedAt != nil {
		out.ApprovedBy.Set(uuid.MustParse(*rec.ApprovedBy))
		out.ApprovedByEmail.Set(*rec.ApprovedByEmail)
		out.ApprovedAt.Set(*rec.ApprovedAt)
	}
	return out, json.Unmarshal(rec.RawManifest, &out.Manifest)
}

func digestParam(r *http.Request) (string, error) {
	digest := r.PathValue("plugin_digest")
	if !pluginidentity.ValidDigest(digest) {
		return "", problem.Fail(http.StatusBadRequest, "invalid_identifier", "Identify the plugin by the lowercase hexadecimal SHA-256 digest of its module.")
	}
	return digest, nil
}
