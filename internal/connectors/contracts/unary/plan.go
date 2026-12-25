// Package unary compiles strict unary contracts without a generation
// representation. Live authority, retries and accounting remain gateway-owned.
package unary

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/contracts"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operations"
	"github.com/tyk-swe/olp/internal/domain/operations/registry"
)

const maxBodyBytes = 64 << 20

type Config struct {
	Provider                                 connectors.Config
	ProviderID, RevisionID, Model, Operation string
	AllowProviderFetchedDocuments            bool
}
type Context struct {
	Headers               http.Header
	Query                 url.Values
	Route, ClientContract string
}
type Template struct {
	config   Config
	profile  connectors.Profile
	codec    operations.Dialect
	defaults map[string]json.RawMessage
	origins  []connectors.DefaultProvenance
	serving  oif.ServingIdentity
	inputs   map[string]bool
}
type Plan struct {
	template          *Template
	config            connectors.Config
	source, effective oif.Request
	view              oif.View
	prepared          oif.Prepared
	receipt           oif.Receipt
	mapping           *operations.Mapping
	route             string
	estimate          int64
	query             url.Values
	wireBody          []byte
}
type Result struct {
	Envelope  oif.Result
	projected oif.Result
	View      oif.View
	Body      []byte
	Usage     *operations.Usage
}

func Compile(config Config) (*Template, error) {
	config.Provider = config.Provider.Clone()
	p, err := config.Provider.Profile()
	if err != nil || config.Provider.ValidateProfile() != nil {
		return nil, operations.Error("target_capability", "/profile", "explicit_profile", "A registered versioned operation profile is required.")
	}
	codec, ok := registry.Lookup(p.OperationDialect(config.Operation))
	if !ok || !slices.Contains(p.Operations, config.Operation) || codec.Operation.ID != config.Operation {
		return nil, operations.Error("target_capability", "/operation", "operation_contract", "The profile has no registered unary operation contract.")
	}
	if !config.Provider.ValidModel(config.Provider.Model(config.Model)) {
		return nil, operations.Error("resource_affinity", "/model", "serving_binding", "The configured serving model is invalid.")
	}
	defaults, origins, err := config.Provider.DefaultsFor(config.Operation, config.Model)
	if err != nil {
		return nil, operations.Error("target_capability", "/defaults", "native_defaults", "The operation defaults are invalid.")
	}
	serving := config.Provider.ServingIdentity(config.ProviderID, config.RevisionID, config.Model)
	var schema struct {
		Required []string `json:"required"`
	}
	_ = json.Unmarshal(codec.RequestSchema, &schema)
	inputs := map[string]bool{"model": true}
	for _, name := range schema.Required {
		inputs[name] = true
	}
	return &Template{config: config, profile: p, codec: codec, defaults: defaults, origins: origins, serving: serving, inputs: inputs}, nil
}
func Parse(dialect string, body []byte, maxBytes int) (oif.Request, error) {
	d, ok := registry.Lookup(dialect)
	if !ok {
		return oif.Request{}, operations.Error("target_capability", "/dialect", "registered_dialect", "The native dialect is not registered.")
	}
	if trimmed := bytes.TrimSpace(body); len(trimmed) == 0 || trimmed[0] != '{' {
		return oif.Request{}, operations.Invalid("request", "The native request must be one JSON object.")
	}
	doc, err := oif.ParseJSON(body, oif.Limits{MaxBytes: maxBytes})
	if err != nil {
		return oif.Request{}, err
	}
	return oif.NewRequest(oif.Descriptor{Operation: d.Operation, Dialect: d.Identity, Execution: oif.Execution{Delivery: "unary", Lifetime: "request", Submission: "immediate", Effects: []string{"inference"}}}, doc)
}

func ParseDocument(dialect string, doc oif.Document) (oif.Request, error) {
	d, ok := registry.Lookup(dialect)
	if !ok {
		return oif.Request{}, operations.Error("target_capability", "/dialect", "registered_dialect", "The native dialect is not registered.")
	}
	if !doc.Valid() || doc.Root().Kind() != oif.Object {
		return oif.Request{}, operations.Invalid("request", "The native request must be one JSON object.")
	}
	return oif.NewRequest(oif.Descriptor{Operation: d.Operation, Dialect: d.Identity, Execution: oif.Execution{Delivery: "unary", Lifetime: "request", Submission: "immediate", Effects: []string{"inference"}}}, doc)
}

func (t *Template) SupportsSourceDialect(id string) bool {
	source := oif.Identity{ID: id, Revision: operations.Revision}
	_, mapped := registry.Catalog().Mapping(source, t.codec.Identity)
	return source == t.codec.Identity || mapped
}

func (t *Template) Bind(source oif.Request, ctx Context) (*Plan, error) {
	if ctx.ClientContract != "" && ctx.ClientContract != operations.RawVectorClient {
		return nil, operations.Error("state_carrier", "/client_contract", "registered_client_contract", "The requested client contract is not registered.")
	}
	sourceCodec, sourceView, err := t.validateSource(source, ctx)
	if err != nil {
		return nil, err
	}
	config, semanticDispositions, err := contracts.BindSemantic(contracts.SemanticBinding{
		Provider: t.config.Provider,
		Profile:  t.profile,
		Headers:  ctx.Headers,
		Query:    ctx.Query,
		Native:   sourceCodec.Identity == t.codec.Identity,
		Evidence: t.codec.Evidence,
	})
	if err != nil {
		return nil, err
	}
	class := "native_identity"
	document := source.Document()
	var mapping *operations.Mapping
	var provenance []oif.Provenance
	if sourceCodec.Identity != t.codec.Identity {
		m, ok := registry.Catalog().Mapping(sourceCodec.Identity, t.codec.Identity)
		if !ok {
			return nil, operations.Error("target_capability", "/dialect", "qualified_mapping", "No complete qualified mapping links these operation dialects.")
		}
		document, provenance, err = m.Lower(source, sourceView)
		if err != nil {
			return nil, err
		}
		mapping = &m
		class = "qualified_interaction"
	}
	descriptor := source.Descriptor()
	descriptor.Dialect = t.codec.Identity
	descriptor.Profile = oif.Identity{ID: t.profile.ID, Revision: t.profile.Revision}
	effective, dispositions, err := t.effectiveRequest(descriptor, document)
	if err != nil {
		return nil, err
	}
	if mapping != nil && mapping.ValidateEffective != nil {
		if err := mapping.ValidateEffective(source, effective); err != nil {
			return nil, err
		}
	}
	view, err := t.codec.Request(effective)
	if err != nil {
		return nil, err
	}
	if t.codec.DocumentLocation != nil {
		if location, external := t.codec.DocumentLocation(effective); external && !t.config.Provider.AllowsDocumentURI(location) {
			return nil, operations.Error("storage_scope", "/document", "document_location_prefix", "The document location is outside the connection's configured document URI prefixes.")
		}
	}
	if t.codec.FetchedDocument != nil && t.codec.FetchedDocument(effective) && !t.config.AllowProviderFetchedDocuments {
		return nil, operations.Error("content_egress", "/document", "provider_fetched_documents", "This route does not allow the provider to fetch document URLs. Enable provider-fetched documents on the route or send the document inline.")
	}
	query, wireBody, err := t.operationWire(effective, view)
	if err != nil {
		return nil, err
	}
	for _, pair := range []struct {
		codec operations.Dialect
		view  oif.View
	}{{sourceCodec, sourceView}, {t.codec, view}} {
		if pair.codec.RequiredClient != nil {
			required := pair.codec.RequiredClient(pair.view)
			if required != "" && ctx.ClientContract != required {
				return nil, operations.Error("state_carrier", "/client_contract", "raw_vector_storage", "This native vector storage requires the explicit versioned raw-storage client contract.")
			}
		}
	}
	origin := oif.IdentityBinding
	reason := "registered native model binding and omission defaults"
	if mapping != nil {
		origin = oif.QualifiedMapping
		reason = mapping.Evidence
	}
	prepared, err := oif.PrepareDestination(source, descriptor, effective.Document(), origin, reason)
	if err != nil {
		return nil, err
	}
	prepared = prepared.WithProvenance(effective.Provenance()...).WithProvenance(provenance...)
	evidence := []string{t.codec.Evidence}
	if mapping != nil {
		evidence = append(evidence, mapping.Evidence)
	}
	receipt := oif.Receipt{Class: class, Operation: t.codec.Operation.ID, SourceDialect: sourceCodec.Identity.ID, TargetDialect: t.codec.Identity.ID, ProfileID: t.profile.ID, ProfileRevision: t.profile.Revision, Serving: t.serving, Dispositions: append(dispositions, semanticDispositions...), Evidence: evidence, Obligations: oif.Obligations{Delivery: "unary", Lifetime: "request", Submission: "immediate", Continuation: "none", Effects: []string{"inference"}, Retry: "before_dispatch_or_definitive_rejection", MaxBodyBytes: maxBodyBytes, RejectAmbiguousFailover: true, GuardResults: true}}
	var estimate int64
	if sourceCodec.Estimate != nil {
		estimate = sourceCodec.Estimate(sourceView)
	}
	if t.codec.Estimate != nil {
		estimate = max(estimate, t.codec.Estimate(view))
	}
	return &Plan{template: t, config: config, source: source, effective: effective, view: view, prepared: prepared, receipt: receipt, mapping: mapping, route: ctx.Route, estimate: estimate, query: query, wireBody: wireBody}, nil
}

func (t *Template) validateSource(source oif.Request, ctx Context) (operations.Dialect, oif.View, error) {
	sourceCodec, ok := registry.Lookup(source.Descriptor().Dialect.ID)
	if !ok || sourceCodec.Identity != source.Descriptor().Dialect || source.Descriptor().Operation != t.codec.Operation {
		return operations.Dialect{}, nil, operations.Error("target_capability", "/operation", "matching_operation", "Source and target operation contracts differ.")
	}
	if len(source.Provenance()) != 0 {
		return operations.Dialect{}, nil, operations.Error("policy_conflict", "/request", "source_identity", "Strict operations require the original caller source.")
	}
	if sourceCodec.ValidateRoute != nil {
		if err := sourceCodec.ValidateRoute(source, ctx.Route); err != nil {
			return operations.Dialect{}, nil, err
		}
	}
	sourceView, err := sourceCodec.Request(source)
	if err != nil {
		return operations.Dialect{}, nil, err
	}
	if model := operations.Member(source.Document().Root(), "model"); model.Kind() != oif.Absent {
		text, ok := model.Text()
		if !ok || strings.TrimPrefix(text, "models/") != strings.TrimPrefix(ctx.Route, "models/") {
			return operations.Dialect{}, nil, operations.Error("resource_affinity", "/model", "route_identity", "The native model must agree with the selected route.")
		}
	}
	return sourceCodec, sourceView, nil
}
func (t *Template) effectiveRequest(descriptor oif.Descriptor, document oif.Document) (oif.Request, []oif.Disposition, error) {
	effective, _ := oif.NewRequest(descriptor, document)
	changes := []oif.Change{}
	dispositions := []oif.Disposition{{Field: "/request", Disposition: "preserved", Rule: "native_source_identity", Evidence: t.codec.Evidence}}
	for _, name := range slices.Sorted(maps.Keys(t.defaults)) {
		if _, present := document.Root().Lookup(name); present {
			continue
		}
		origin := oif.ProviderDefault
		rule := "provider_default"
		for _, p := range t.origins {
			if p.Pointer == operations.Pointer("", name) {
				rule = p.Source
				if strings.HasPrefix(rule, "binding_default") {
					origin = oif.ModelDefault
				}
				break
			}
		}
		changes = append(changes, oif.Change{Pointer: operations.Pointer("", name), Value: string(t.defaults[name]), Origin: origin, Reason: "declared absent-only operation default"})
		dispositions = append(dispositions, oif.Disposition{Field: operations.Pointer("", name), Disposition: "introduced", Rule: rule, Evidence: t.codec.Evidence})
	}
	effective, err := effective.WithChanges(changes...)
	if err != nil {
		return oif.Request{}, nil, err
	}
	// Model hooks return only identity changes. The codec owns nested model paths.
	if t.codec.BindModel != nil {
		bound, err := t.codec.BindModel(effective.Document(), t.serving.Model)
		if err != nil {
			return oif.Request{}, nil, err
		}
		for _, change := range bound {
			if change.Origin != oif.IdentityBinding || change.Remove {
				return oif.Request{}, nil, operations.Error("target_capability", "/model", "identity_binding", "The registered model overlay is invalid.")
			}
		}
		effective, err = effective.WithChanges(bound...)
		if err != nil {
			return oif.Request{}, nil, err
		}
	}
	return effective, dispositions, nil
}
func (t *Template) operationWire(effective oif.Request, view oif.View) (url.Values, []byte, error) {
	var query url.Values
	var wireBody []byte
	var err error
	switch transport := t.codec.Transport.(type) {
	case operations.QueryTransport:
		query, err = transport.Query(effective)
		if err != nil {
			return nil, nil, err
		}
		if err := validateQuery(query); err != nil {
			return nil, nil, err
		}
	case operations.PollTransport:
		wire, wireErr := transport.Wire(view)
		if wireErr != nil {
			return nil, nil, wireErr
		}
		if err := validateWireQuery(wire.Query); err != nil {
			return nil, nil, err
		}
		if len(wire.Body) == 0 {
			return nil, nil, operations.Error("fidelity_protocol_violation", "/transport", "poll_submit_body", "A polling transport submits a body.")
		}
		query, wireBody = wire.Query, wire.Body
	}
	return query, wireBody, nil
}
func validateQuery(values url.Values) error {
	if len(values) == 0 || len(values) > 32 {
		return operations.Error("target_capability", "/transport", "bounded_query", "The lowered query parameters exceed their declared bounds.")
	}
	for name, list := range values {
		if !operations.ValidLabel(name) || len(list) == 0 || len(list) > 8 {
			return operations.Error("target_capability", "/transport", "bounded_query", "The lowered query parameters exceed their declared bounds.")
		}
		for _, value := range list {
			if len(value) > 2048 {
				return operations.Error("target_capability", "/transport", "bounded_query", "The lowered query parameters exceed their declared bounds.")
			}
		}
	}
	if len(values.Encode()) > 8192 {
		return operations.Error("target_capability", "/transport", "bounded_query", "The lowered query parameters exceed their declared bounds.")
	}
	return nil
}
func (p *Plan) Prepared() oif.Prepared       { return p.prepared }
func (p *Plan) Body() []byte                 { return p.prepared.Document().Bytes() }
func (p *Plan) Config() connectors.Config    { return p.config.Clone() }
func (p *Plan) Serving() oif.ServingIdentity { return p.receipt.Serving }
func (p *Plan) Estimate() int64              { return p.estimate }
func (p *Plan) Parameters() []string {
	out := []string{}
	for _, member := range p.effective.Document().Root().Members() {
		if !p.template.inputs[member.Name] {
			out = append(out, member.Name)
		}
	}
	return out
}
func (p *Plan) Receipt() oif.Receipt {
	out := p.receipt
	out.Dispositions = slices.Clone(out.Dispositions)
	out.Evidence = slices.Clone(out.Evidence)
	out.Obligations.Effects = slices.Clone(out.Obligations.Effects)
	return out
}
func (p *Plan) EffectiveRequest() oif.Request { return p.effective }
func (p *Plan) Endpoint() (string, error) {
	return p.config.OperationURL(p.template.codec, p.template.config.Model)
}
func (p *Plan) Transport() operations.Transport {
	return p.template.codec.TransportKind()
}
func (p *Plan) Method() string {
	if p.Transport() == operations.TransportGetQuery {
		return http.MethodGet
	}
	return http.MethodPost
}
func (p *Plan) WireBody() []byte {
	switch p.Transport() {
	case operations.TransportGetQuery:
		return nil
	case operations.TransportPoll202:
		return p.wireBody
	}
	return p.Body()
}
func (p *Plan) RequestURL() (string, error) {
	endpoint, err := p.Endpoint()
	if err != nil {
		return "", err
	}
	if len(p.query) == 0 {
		return endpoint, nil
	}
	return endpoint + "?" + p.query.Encode(), nil
}
func (p *Plan) Decode(body []byte) (Result, error) {
	doc, err := oif.ParseJSON(body, oif.Limits{MaxBytes: maxBodyBytes})
	if err != nil {
		return Result{}, operations.Violation("/result", "Native result is malformed or exceeds its declared bounds.")
	}
	envelope, _ := oif.NewResult(p.prepared.Descriptor(), doc, oif.Complete)
	view, err := p.template.codec.Result(p.effective, envelope)
	if err != nil {
		return Result{}, err
	}
	var usage *operations.Usage
	if p.template.codec.Usage != nil {
		usage = p.template.codec.Usage(view)
	}
	output := doc
	if p.mapping != nil {
		output, err = p.mapping.Project(p.source, envelope, view, p.route)
	} else if p.template.codec.BindResultModel != nil {
		var changes []oif.Change
		changes, err = p.template.codec.BindResultModel(doc, p.route)
		if err == nil {
			output, err = oif.Apply(doc, changes)
		}
	}
	if err != nil {
		return Result{Envelope: envelope, View: view, Usage: usage}, err
	}
	projected, _ := oif.NewResult(p.source.Descriptor(), output, oif.Complete)
	return Result{Envelope: envelope, projected: projected, View: view, Body: output.Bytes(), Usage: usage}, nil
}
