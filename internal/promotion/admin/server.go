package admin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/oapi-codegen/nullable"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/identity/saml"
	"github.com/tyk-swe/olp/internal/identity/scim"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/promotion/agents"
	"github.com/tyk-swe/olp/internal/promotion/identity"
	"github.com/tyk-swe/olp/internal/promotion/litellm"
	"github.com/tyk-swe/olp/internal/promotion/mcp"
	"github.com/tyk-swe/olp/internal/promotion/portkey"
	"github.com/tyk-swe/olp/internal/promotion/project"
	"github.com/tyk-swe/olp/internal/promotion/provider"
	"github.com/tyk-swe/olp/internal/promotion/route"
	"github.com/tyk-swe/olp/internal/providers"
	"github.com/tyk-swe/olp/internal/usage/pricebook"
)

const maxDocument = 4 << 20

type Deps struct {
	Access     *access.Server
	SAML       *saml.API
	SCIM       *scim.API
	Egress     *egress.Policy
	Normalizer pricebook.Normalizer
	Drafts     *providers.Drafts
	Secrets    secrets.SecretStore
}

type API struct {
	access       *access.Server
	egress       *egress.Policy
	normalizer   pricebook.Normalizer
	identity     identity.Deps
	providers    provider.Deps
	vault        promotion.Vault
	publications agents.Deps
}

type desired struct {
	sections
	bindings     promotion.Bindings
	planners     []promotion.Planner
	digest       string
	expected     *string
	codeBindings *contract.ConfigurationCodeBindings
}

type notApplicable struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail"`
	contract.ConfigurationPlanResponse
}

func (notApplicable) Error() string { return "configuration_not_applicable" }

func NewAPI(deps Deps) *API {
	vault := promotion.Vault{Keys: deps.Secrets.Keys, Installation: deps.Secrets.Installation}
	return &API{
		access:       deps.Access,
		egress:       deps.Egress,
		normalizer:   deps.Normalizer,
		identity:     identity.Deps{Access: deps.Access, SAML: deps.SAML, SCIM: deps.SCIM},
		providers:    provider.Deps{Egress: deps.Egress, Vault: vault, Drafts: deps.Drafts},
		vault:        vault,
		publications: agents.Deps{Vault: vault, Egress: deps.Egress},
	}
}

func (s *API) Register(mux *http.ServeMux) {
	s.access.Route(mux, "GET /api/v1/configuration/export", s.export)
	s.access.Route(mux, "POST /api/v1/configuration/import/litellm", s.importLiteLLM, access.MaxBody(maxDocument))
	s.access.Route(mux, "POST /api/v1/configuration/import/portkey", s.importPortkey, access.MaxBody(maxDocument))
	s.access.Route(mux, "POST /api/v1/configuration/plan", s.plan, access.MaxBody(maxDocument))
	s.access.Route(mux, "POST /api/v1/configuration/apply", s.apply, access.MaxBody(maxDocument), access.Deadline(60*time.Second))
}

func (s *API) export(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	current, err := read(r.Context(), s.access.Pool)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := identity.Authorize(current.identity, p); err != nil {
		return httpkit.Reply{}, err
	}
	exportedAt := time.Now().UTC().Truncate(time.Second)
	document, err := current.render(&exportedAt)
	if err != nil {
		return httpkit.Reply{}, err
	}
	digest, err := promotion.Digest(document, current.draftVersions)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(contract.ConfigurationExportResponse{Digest: digest, Document: document}), nil
}

func (s *API) importLiteLLM(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var request contract.LiteLLMImportRequest
	if err := httpkit.DecodeUnique(r, &request); err != nil {
		return httpkit.Reply{}, err
	}
	result, err := litellm.Translate(request.Yaml)
	if err != nil {
		return httpkit.Reply{}, err
	}
	names := promotion.NamesOf(result.Document)
	parsedProviders, err := provider.ParseAll(result.Document.Providers, names, s.providers)
	if err != nil {
		return httpkit.Reply{}, err
	}
	parsedRoutes, err := route.Parse(result.Document)
	if err != nil {
		return httpkit.Reply{}, err
	}
	renderedProviders, err := provider.Render(parsedProviders)
	if err != nil {
		return httpkit.Reply{}, err
	}
	renderedRoutes, err := route.Render(parsedRoutes.Configuration)
	if err != nil {
		return httpkit.Reply{}, err
	}
	result.Document.Providers = renderedProviders
	result.Document.Routes = renderedRoutes
	return httpkit.OK(contract.LiteLLMImportResponse{
		Document:            result.Document,
		RequiredCredentials: result.RequiredCredentials,
		Warnings:            result.Warnings,
	}), nil
}

func (s *API) importPortkey(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var request contract.PortkeyImportRequest
	if err := httpkit.DecodeUnique(r, &request); err != nil {
		return httpkit.Reply{}, err
	}
	result, err := portkey.Translate(request.Json)
	if err != nil {
		return httpkit.Reply{}, err
	}
	names := promotion.NamesOf(result.Document)
	parsedProviders, err := provider.ParseAll(result.Document.Providers, names, s.providers)
	if err != nil {
		return httpkit.Reply{}, err
	}
	parsedRoutes, err := route.Parse(result.Document)
	if err != nil {
		return httpkit.Reply{}, err
	}
	renderedProviders, err := provider.Render(parsedProviders)
	if err != nil {
		return httpkit.Reply{}, err
	}
	renderedRoutes, err := route.Render(parsedRoutes.Configuration)
	if err != nil {
		return httpkit.Reply{}, err
	}
	result.Document.Providers = renderedProviders
	result.Document.Routes = renderedRoutes
	return httpkit.OK(contract.PortkeyImportResponse{
		Document:            result.Document,
		RequiredCredentials: result.RequiredCredentials,
		Warnings:            result.Warnings,
	}), nil
}

func (s *API) plan(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	d, err := s.decode(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	ctx := r.Context()
	directory, err := authorize(ctx, s.access.Pool, p, d)
	if err != nil {
		return httpkit.Reply{}, err
	}
	result, err := evaluate(ctx, s.access.Pool, directory, d)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(result), nil
}

func (s *API) apply(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	d, err := s.decode(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	requestPrint, err := d.fingerprint()
	if err != nil {
		return httpkit.Reply{}, err
	}
	ctx := r.Context()
	admitted := func(tx pgx.Tx, p authz.Principal) (admission, error) {
		directory, err := authorize(ctx, tx, p, d)
		return admission{principal: p, directory: directory}, err
	}
	ready, replayed, err := s.ready(r, d, requestPrint, admitted)
	if err != nil {
		return applyReply(httpkit.Reply{}, err)
	}
	if replayed != nil {
		return *replayed, nil
	}
	reply, err := access.Mutate(s.access, r, access.Installation().Authority().Publish(), requestPrint, admitted, func(tx pgx.Tx, p authz.Principal, current admission) (httpkit.Reply, access.Event, error) {
		result, err := applicable(ctx, tx, current.directory, d)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := s.applySections(r, tx, p, d, ptr.Value(ready)); err != nil {
			return httpkit.Reply{}, access.Event{}, applyConflict(result, err)
		}
		return httpkit.OK(result), access.Event{Action: "configuration.apply", Resource: "configuration", ID: result.Digest}, nil
	})
	return applyReply(reply, err)
}

func applyReply(reply httpkit.Reply, err error) (httpkit.Reply, error) {
	// A refusal changes nothing and is never stored for replay, so the same
	// Idempotency-Key applies the artifact once its conflicts are resolved.
	if refused, ok := errors.AsType[notApplicable](err); ok {
		return httpkit.Reply{Status: http.StatusConflict, Body: refused}, nil
	}
	return reply, err
}

type admission struct {
	principal authz.Principal
	directory promotion.Directory
}

func (s *API) ready(r *http.Request, d desired, requestPrint fingerprint, admitted func(pgx.Tx, authz.Principal) (admission, error)) (*prepared, *httpkit.Reply, error) {
	if !d.needsPrepare() {
		return nil, nil, nil
	}
	current, replayed, err := access.Preflight(s.access, r, access.Installation().Authority().Publish(), requestPrint, admitted)
	if err != nil || replayed != nil {
		return nil, replayed, err
	}
	if _, err := applicable(r.Context(), s.access.Pool, current.directory, d); err != nil {
		return nil, nil, err
	}
	ready, err := s.prepare(r.Context(), current, d)
	return &ready, nil, err
}

func (s *API) decode(r *http.Request) (desired, error) {
	var request contract.ConfigurationPromotionRequest
	if err := httpkit.DecodeUnique(r, &request); err != nil {
		return desired{}, err
	}
	if request.Document.ApiVersion == "" {
		return desired{}, problem.Invalid("document", "Send the configuration artifact.")
	}
	if !request.Document.ApiVersion.Valid() {
		return desired{}, problem.Fail(http.StatusUnprocessableEntity, "unsupported_api_version", "The artifact declares an unsupported api_version.")
	}
	parsed, err := s.parse(request.Document, request.CodeBindings)
	if err != nil {
		return desired{}, err
	}
	bindings, err := promotion.ParseBindings(request)
	if err != nil {
		return desired{}, err
	}
	planners := s.planners(parsed, promotion.NamesOf(request.Document), bindings)
	if err := promotion.Claimed(bindings, claims(planners)); err != nil {
		return desired{}, err
	}
	rendered, err := parsed.render(nil)
	if err != nil {
		return desired{}, err
	}
	digest, err := promotion.Digest(rendered, nil)
	if err != nil {
		return desired{}, err
	}
	return desired{
		sections:     parsed,
		bindings:     bindings,
		planners:     planners,
		digest:       digest,
		expected:     expectedDigest(request.ExpectedDigest),
		codeBindings: declaredCode(request.CodeBindings),
	}, nil
}

func claims(planners []promotion.Planner) []promotion.Claim {
	var all []promotion.Claim
	for _, planner := range planners {
		all = append(all, planner.Claims...)
	}
	return all
}

func expectedDigest(value nullable.Nullable[string]) *string {
	digest, ok := promotion.Present(value)
	if !ok {
		return nil
	}
	return &digest
}

func (s *API) prepare(ctx context.Context, current admission, d desired) (prepared, error) {
	workload, err := identity.Prepare(ctx, d.identity, current.principal, s.identity)
	if err != nil {
		return prepared{}, err
	}
	servers, err := mcp.Prepare(ctx, s.access.Pool, current.principal, current.directory, d.servers, d.bindings, s.vault)
	if err != nil {
		return prepared{}, err
	}
	publications, err := agents.Prepare(ctx, s.access.Pool, current.principal, current.directory, d.publications, d.bindings, s.publications)
	if err != nil {
		return prepared{}, err
	}
	return prepared{workload: workload, servers: servers, publications: publications}, nil
}

func (d desired) needsPrepare() bool {
	return d.identity.NeedsPrepare() || len(d.servers) > 0 || agents.NeedsPrepare(d.publications)
}

func authorize(ctx context.Context, q database.Queryer, p authz.Principal, d desired) (promotion.Directory, error) {
	if d.bindings.HasExternal() {
		if err := p.Authorize(authz.Settings); err != nil {
			return promotion.Directory{}, err
		}
	}
	directory, err := project.ReadDirectory(ctx, q)
	if err != nil {
		return promotion.Directory{}, err
	}
	for _, planner := range d.planners {
		if planner.Authorize == nil {
			continue
		}
		if err := planner.Authorize(ctx, q, p, directory); err != nil {
			return promotion.Directory{}, err
		}
	}
	return directory, nil
}

type bindingDigest struct {
	Ref    promotion.Ref `json:"ref"`
	SHA256 string        `json:"sha256"`
}

type fingerprint struct {
	DocumentDigest string                              `json:"document_digest"`
	ExpectedDigest *string                             `json:"expected_digest"`
	SecretBindings []bindingDigest                     `json:"secret_bindings"`
	CodeBindings   *contract.ConfigurationCodeBindings `json:"code_bindings,omitempty"`
}

func (d desired) fingerprint() (fingerprint, error) {
	secrets := make([]bindingDigest, 0, len(d.bindings))
	for _, ref := range slices.Sorted(maps.Keys(d.bindings)) {
		sum, err := credentialDigest(d.bindings[ref])
		if err != nil {
			return fingerprint{}, err
		}
		secrets = append(secrets, bindingDigest{Ref: ref, SHA256: sum})
	}
	return fingerprint{DocumentDigest: d.digest, ExpectedDigest: d.expected, SecretBindings: secrets, CodeBindings: d.codeBindings}, nil
}

func credentialDigest(credential promotion.Credential) (string, error) {
	var material []byte
	switch c := credential.(type) {
	case promotion.External:
		reference, err := json.Marshal(c.Reference)
		if err != nil {
			return "", err
		}
		material = append([]byte("external:"), reference...)
	case promotion.Sealed:
		material = []byte("sealed:" + c.Secret)
	default:
		return "", fmt.Errorf("unknown credential %T", credential)
	}
	sum := sha256.Sum256(material)
	return hex.EncodeToString(sum[:]), nil
}

func declaredCode(bindings *contract.ConfigurationCodeBindings) *contract.ConfigurationCodeBindings {
	declared := ptr.Value(bindings)
	if len(ptr.Value(declared.Credentials))+len(ptr.Value(declared.Users))+len(ptr.Value(declared.ApiKeys)) == 0 {
		return nil
	}
	return bindings
}
