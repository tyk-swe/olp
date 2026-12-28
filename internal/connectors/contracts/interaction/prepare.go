package interaction

import (
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/contracts"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func (t *Template) Bind(request *wire.Request, context Context) (*Plan, error) {
	if err := t.validateBindRequest(request, context); err != nil {
		return nil, err
	}
	native := request.OIF().Descriptor().Dialect == wire.Descriptor(t.wire, request.Stream).Dialect
	config, headerReceipt, err := contracts.BindSemantic(contracts.SemanticBinding{
		Provider:                 t.config.Provider,
		Profile:                  t.profile,
		Headers:                  context.Headers,
		Query:                    context.Query,
		Native:                   native,
		Evidence:                 evidenceNative,
		SkipGeminiStreamSelector: request.Family == wire.GeminiStream,
	})
	if err != nil {
		return nil, err
	}
	prepared, receipt, err := t.prepareBody(request, context, native)
	if err != nil {
		return nil, err
	}
	effective := prepared.Document()
	if err := config.ValidateCompletionRequest(effective); err != nil {
		return nil, err
	}
	if err := checkAssetResources(effective, t.wire, context.ResolvedResources); err != nil {
		return nil, err
	}
	obligations, err := applyStateObligations(effective, t.wire, context, receipt.Obligations)
	if err != nil {
		return nil, err
	}
	hosted, hostingDispositions, err := t.wrapHostedBody(request, config, prepared, effective)
	if err != nil {
		return nil, err
	}
	effectiveRequest, err := wire.NewRequest(t.wire, request.Route, request.Stream, effective)
	if err != nil {
		return nil, err
	}
	finalReceipt := oif.Receipt{
		Class:           receipt.Class,
		Operation:       receipt.Operation,
		SourceDialect:   receipt.SourceDialect,
		TargetDialect:   receipt.TargetDialect,
		ProfileID:       receipt.ProfileID,
		ProfileRevision: receipt.ProfileRevision,
		Serving:         receipt.Serving,
		Evidence:        receipt.Evidence,
		Obligations:     obligations,
		Dispositions:    compactDispositions(slices.Concat(receipt.Dispositions, hostingDispositions, headerReceipt)),
	}
	return &Plan{
		effectiveRequest: effectiveRequest,
		template:         t,
		config:           config,
		prepared:         hosted.WithProfile(oif.Identity{ID: t.profile.ID, Revision: t.profile.Revision}),
		effective:        effective,
		sourceFamily:     request.Family,
		stream:           request.Stream,
		route:            request.Route,
		receipt:          finalReceipt,
	}, nil
}

func (t *Template) validateBindRequest(request *wire.Request, context Context) error {
	if request == nil || !request.OIF().Document().Valid() || request.Family.Operation() != "generation" {
		return incompatible("target_capability", "/operation", "operation_contract", "This template admits generation requests only.")
	}
	descriptor := request.OIF().Descriptor()
	expected := wire.Descriptor(request.Family, request.Stream)
	if descriptor.Operation != expected.Operation || descriptor.Dialect != expected.Dialect || descriptor.Execution.Delivery != expected.Execution.Delivery {
		return incompatible("target_capability", "/request", "source_identity_consistency", "The request adapter disagrees with its immutable source contract.")
	}
	if request.Family == wire.Chat || request.Family == wire.Responses || request.Family == wire.Anthropic {
		stream := member(request.OIF().Document().Root(), "stream")
		if (stream.Raw() == "true") != request.Stream {
			return incompatible("target_capability", "/stream", "source_delivery_consistency", "The selected delivery mode disagrees with the native source.")
		}
	}
	if request.OIF().Document().Len() > t.config.MaxBodyBytes {
		return incompatible("target_capability", "/request", "bounded_buffering", "The request exceeds the compiled body limit.")
	}
	if context.RequiredServing != nil && *context.RequiredServing != t.serving {
		return incompatible("resource_affinity", "/resources", "serving_affinity", "The resolved resource belongs to a different serving identity.")
	}
	if len(context.ResolvedResources) > 0 && context.RequiredServing == nil {
		return incompatible("resource_affinity", "/resources", "serving_affinity", "Verified resource references require their native serving identity.")
	}
	return nil
}

func (t *Template) baseReceipt(request *wire.Request, native bool) oif.Receipt {
	delivery := "unary"
	if request.Stream {
		delivery = "incremental"
	}
	class, evidence, continuation := NativeIdentity, []string{evidenceNative}, "client_native_history"
	if !native {
		class, evidence, continuation = QualifiedInteraction, []string{evidenceText}, "stateless_text_history"
	}
	return oif.Receipt{
		Class:           class,
		Operation:       "generation",
		SourceDialect:   request.OIF().Descriptor().Dialect.ID,
		TargetDialect:   wire.Descriptor(t.wire, request.Stream).Dialect.ID,
		ProfileID:       t.profile.ID,
		ProfileRevision: t.profile.Revision,
		Serving:         t.serving,
		Evidence:        evidence,
		Obligations: oif.Obligations{
			Delivery:                delivery,
			Lifetime:                "request",
			Submission:              "immediate",
			Effects:                 []string{"inference"},
			Continuation:            continuation,
			Retry:                   "same_serving_before_send_or_definitive_rejection",
			MaxBodyBytes:            t.config.MaxBodyBytes,
			MaxEventBytes:           t.config.MaxEventBytes,
			RejectAmbiguousFailover: true,
			GuardResults:            true,
		},
	}
}

func (t *Template) prepareBody(request *wire.Request, context Context, native bool) (oif.Prepared, oif.Receipt, error) {
	receipt := t.baseReceipt(request, native)
	if native {
		prepared, dispositions, err := t.prepareNative(request)
		if err != nil {
			return oif.Prepared{}, oif.Receipt{}, err
		}
		receipt.Dispositions = dispositions
		return prepared, receipt, nil
	}
	if context.ContinuationVersion != "" {
		prepared, err := t.prepareTools(request, context, &receipt)
		return prepared, receipt, err
	}
	prepared, err := t.prepareText(request, &receipt)
	return prepared, receipt, err
}

// Hosting wrappers may only perform the reviewed address/model/API-revision
// binding. Semantic preparation is already complete and its document retained.
func (t *Template) wrapHostedBody(request *wire.Request, config connectors.Config, prepared oif.Prepared, effective oif.Document) (oif.Prepared, []oif.Disposition, error) {
	if t.profile.Hosting != "vertex-anthropic" && t.profile.Hosting != "bedrock-anthropic-invoke" {
		return prepared, nil, nil
	}
	wrapped, changed, err := config.WrapDocument(effective, t.wire)
	if err != nil {
		if _, ok := errors.AsType[*oif.SourceError](err); ok {
			return oif.Prepared{}, nil, incompatible("target_capability", "/request", "bounded_buffering", "The hosted invocation exceeds its compiled bounds.")
		}
		return oif.Prepared{}, nil, incompatible("target_capability", "/profile", "hosting_wrapper", "The hosting wrapper conflicts with native request requirements.")
	}
	if !changed {
		return prepared, nil, nil
	}
	if wrapped.Len() > t.config.MaxBodyBytes {
		return oif.Prepared{}, nil, incompatible("target_capability", "/request", "bounded_buffering", "The hosted invocation exceeds its compiled bounds.")
	}
	hosted, err := oif.PrepareDestination(request.OIF(), prepared.Descriptor(), wrapped, oif.IdentityBinding, "qualified hosting model and native API revision binding")
	if err != nil {
		return oif.Prepared{}, nil, err
	}
	disposition := []oif.Disposition{{Field: "/profile", Disposition: "introduced", Rule: "hosting_identity_binding", Evidence: evidenceNative}}
	return hosted.WithProvenance(prepared.Provenance()...), disposition, nil
}

func (t *Template) prepareNative(request *wire.Request) (oif.Prepared, []oif.Disposition, error) {
	srcProvenance := request.OIF().Provenance()
	for _, entry := range srcProvenance {
		if entry.Origin == oif.ExplicitTransform || entry.Origin == oif.TransformedMapping {
			return oif.Prepared{}, nil, incompatible("policy_conflict", "/request", "semantic_preservation", "Strict execution cannot consume a semantically transformed source.")
		}
	}
	root := request.OIF().Document().Root()
	changes, defaultDispositions := t.collectNativeDefaults(root)
	var prepared oif.Prepared
	var dispositions []oif.Disposition
	var err error
	if len(changes) == 0 {
		prepared, dispositions, err = t.bindNativeWithoutDefaults(request, root)
	} else {
		prepared, dispositions, err = t.bindNativeWithDefaults(request, root, srcProvenance, changes, defaultDispositions)
	}
	if err != nil {
		return oif.Prepared{}, nil, err
	}
	if t.wire == wire.Chat {
		effective := prepared.Document().Root()
		if wire.Present(member(effective, "max_tokens")) && wire.Present(member(effective, "max_completion_tokens")) {
			return oif.Prepared{}, nil, incompatible("reasoning_budget", "/max_completion_tokens", "conflicting_budget_scopes", "The effective request combines token controls with distinct scopes; no precedence or equivalence is qualified.")
		}
	}
	if prepared.Document().Len() > t.config.MaxBodyBytes {
		return oif.Prepared{}, nil, incompatible("target_capability", "/defaults", "bounded_buffering", "The effective request exceeds the compiled body limit.")
	}
	return prepared, dispositions, nil
}

func (t *Template) collectNativeDefaults(root oif.Value) ([]oif.Change, []oif.Disposition) {
	if len(t.defaults) == 0 {
		return nil, nil
	}
	var changes []oif.Change
	var dispositions []oif.Disposition
	for _, name := range slices.Sorted(maps.Keys(t.defaults)) {
		if _, present := root.Lookup(name); present {
			continue
		}
		origin, rule := t.nativeDefaultOrigin(name)
		changes = append(changes, oif.Change{
			Pointer: oif.Pointer("", name),
			Value:   string(t.defaults[name]),
			Origin:  origin,
			Reason:  "declared absent-only native operation default",
		})
		dispositions = append(dispositions, oif.Disposition{
			Field:       safeField(name),
			Disposition: "introduced",
			Rule:        rule,
			Evidence:    evidenceNative,
		})
	}
	return changes, dispositions
}

func (t *Template) nativeDefaultOrigin(name string) (oif.Origin, string) {
	pointer := oif.Pointer("", name)
	for _, entry := range t.origins {
		if entry.Pointer != pointer {
			continue
		}
		if strings.HasPrefix(entry.Source, "binding_default") {
			return oif.ModelDefault, entry.Source
		}
		return oif.ProviderDefault, entry.Source
	}
	return oif.ProviderDefault, "provider_default"
}

func (t *Template) bindNativeWithoutDefaults(request *wire.Request, root oif.Value) (oif.Prepared, []oif.Disposition, error) {
	prepared, err := protocols.PrepareIdentity(request, t.serving.Model)
	if err != nil {
		return oif.Prepared{}, nil, incompatible("resource_affinity", "/request", "authorized_identity_overlays", "The source contains changes outside its registered native identity contract.")
	}
	dispositions := slices.Concat(rootDispositions(request, root), provenanceDispositions(prepared.Provenance()))
	return prepared, dispositions, nil
}

func (t *Template) bindNativeWithDefaults(request *wire.Request, root oif.Value, srcProvenance []oif.Provenance, changes []oif.Change, defaultDispositions []oif.Disposition) (oif.Prepared, []oif.Disposition, error) {
	var sourceBound oif.Prepared
	if len(srcProvenance) > 0 {
		var err error
		sourceBound, err = protocols.PrepareIdentity(request, t.serving.Model)
		if err != nil {
			return oif.Prepared{}, nil, incompatible("resource_affinity", "/request", "authorized_identity_overlays", "The source contains changes outside its registered native identity contract.")
		}
	}
	document, err := oif.Apply(request.OIF().Document(), changes)
	if err != nil {
		return oif.Prepared{}, nil, incompatible("target_capability", "/defaults", "native_default_overlay", "Native defaults exceed the source bounds or conflict with its structure.")
	}
	native, err := wire.NewRequest(request.Family, request.Route, request.Stream, document)
	if err != nil {
		return oif.Prepared{}, nil, err
	}
	bound, err := protocols.PrepareIdentity(native, t.serving.Model)
	if err != nil {
		return oif.Prepared{}, nil, incompatible("target_capability", "/defaults", "native_default_overlay", "The declared default cannot satisfy native identity and transport obligations.")
	}
	boundProvenance := bound.Provenance()
	if len(srcProvenance) > 0 {
		boundProvenance = sourceBound.Provenance()
	}
	next, err := oif.PrepareDestination(request.OIF(), bound.Descriptor(), bound.Document(), oif.ProviderDefault, "qualified native omission defaults; source members remain authoritative")
	if err != nil {
		return oif.Prepared{}, nil, err
	}
	changeProvenance := make([]oif.Provenance, len(changes))
	for i, change := range changes {
		changeProvenance[i] = oif.Provenance{Pointer: change.Pointer, Origin: change.Origin, Reason: change.Reason}
	}
	dispositions := slices.Concat(rootDispositions(request, root), provenanceDispositions(boundProvenance), defaultDispositions)
	return next.WithProvenance(bound.Provenance()...).WithProvenance(changeProvenance...), dispositions, nil
}

func rootDispositions(request *wire.Request, root oif.Value) []oif.Disposition {
	dispositions := make([]oif.Disposition, 0, root.Len())
	for i := range root.Len() {
		name := root.MemberAt(i).Name
		disposition, rule := "preserved", "native_source_identity"
		if name == "model" {
			disposition, rule = "bound", "published_model_binding"
		}
		if name == "stream_options" && request.Stream && request.Family == wire.Chat {
			disposition, rule = "transport_bound", "native_usage_observation"
		}
		dispositions = append(dispositions, oif.Disposition{
			Field:       safeField(name),
			Disposition: disposition,
			Rule:        rule,
			Evidence:    evidenceNative,
		})
	}
	return dispositions
}

func provenanceDispositions(entries []oif.Provenance) []oif.Disposition {
	dispositions := make([]oif.Disposition, len(entries))
	for i, entry := range entries {
		dispositions[i] = oif.Disposition{
			Field:       entry.Pointer,
			Disposition: "bound",
			Rule:        string(entry.Origin),
			Evidence:    evidenceNative,
		}
	}
	return dispositions
}

var safeFieldPointers = func() map[string]string {
	names := strings.Fields("model messages input contents system systemInstruction instructions tools toolConfig tool_choice max_tokens max_completion_tokens max_output_tokens temperature top_p top_k n stream stream_options response_format text reasoning reasoning_effort thinking output_config generationConfig inferenceConfig additionalModelRequestFields additionalModelResponseFieldPaths safetySettings stop stop_sequences seed logprobs top_logprobs presence_penalty frequency_penalty user metadata store previous_response_id conversation cachedContent background")
	m := make(map[string]string, len(names))
	for _, n := range names {
		m[n] = oif.Pointer("", n)
	}
	return m
}()

func safeField(name string) string {
	if p, ok := safeFieldPointers[name]; ok {
		return p
	}
	return "/$native"
}

func compactDispositions(input []oif.Disposition) []oif.Disposition {
	out := make([]oif.Disposition, 0, min(len(input), 128))
	seen := map[oif.Disposition]bool{}
	for _, entry := range input {
		if !seen[entry] {
			seen[entry] = true
			out = append(out, entry)
		}
	}
	return out
}
