package connectors

import (
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/operations/registry"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/domain/vendors"
)

type Capability struct {
	Operation string `json:"operation"`
	Surface   string `json:"surface"`
	Mode      string `json:"mode"`
}

type offer struct {
	modes       []string
	kinds       []Kind
	vendors     []string
	allSurfaces bool
	vendorKind  bool
	batchAPI    bool
}

type capabilityGroup struct {
	operation  string
	surface    string
	modes      []string
	routeOrder int
	offers     []offer
}

var (
	unary        = []string{"unary"}
	generating   = []string{"unary", "streaming"}
	asynchronous = []string{"async"}
	realtime     = []string{"realtime"}
	webRTC       = []string{"webrtc"}
	reviewed     = []Kind{KindOpenAI, KindOpenAICompatible, KindAnthropic, KindGemini, KindVertexAI, KindAzureOpenAI, KindBedrock}
	openAIKinds  = []Kind{KindOpenAI, KindAzureOpenAI, KindOpenAICompatible}

	openAIOffer  = []offer{{kinds: openAIKinds}}
	vendorOffer  = []offer{{vendorKind: true}}
	nativeClouds = []Kind{KindVertexAI, KindBedrock}

	openAIEndpoint = (Endpoints{}).DefaultEndpoint(KindOpenAI, "", "")
)

const (
	routeExcluded = iota
	routeGeneration
	routeDecision
	routeTokenCount
	routeEmbeddings
	routeModeration
	routeRerank
	routeOCR
	routeSearch
	routeMedia
	routeBatch
	routeRealtime
	routeBedrockInvoke
	routePassthrough
	routeOperationLimit
)

var capabilityGroups = []capabilityGroup{
	{operation: wire.OperationGeneration, surface: "openai", modes: generating, routeOrder: routeGeneration, offers: []offer{{allSurfaces: true}}},
	{operation: wire.InputTokens.Operation(), surface: "openai", modes: unary, routeOrder: routeTokenCount, offers: []offer{{allSurfaces: true}}},
	{operation: wire.OperationGeneration, surface: "anthropic", modes: generating},
	{operation: wire.AnthropicCount.Operation(), surface: "anthropic", modes: unary},
	{operation: wire.OperationGeneration, surface: "gemini", modes: generating},
	{operation: wire.GeminiCount.Operation(), surface: "gemini", modes: unary},
	{operation: wire.GeminiBatch.Operation(), surface: "gemini", modes: unary, offers: []offer{{kinds: []Kind{KindGemini}}}},
	{operation: wire.Embeddings.Operation(), surface: "openai", modes: unary, routeOrder: routeEmbeddings,
		offers: []offer{{kinds: slices.Concat(openAIKinds, []Kind{KindGemini, KindVertexAI, KindBedrock})}}},
	{operation: wire.Moderation.Operation(), surface: "openai", modes: unary, routeOrder: routeModeration, offers: openAIOffer},
	{operation: wire.Rerank.Operation(), surface: "openai", modes: unary, routeOrder: routeRerank,
		offers: []offer{{kinds: []Kind{KindOpenAICompatible, KindBedrock}, vendorKind: true}}},
	{operation: wire.Translation.Operation(), surface: "openai", modes: unary, offers: openAIOffer},
	{operation: wire.Decisions.Operation(), surface: "openai", modes: unary, routeOrder: routeDecision},
	{operation: wire.OCR.Operation(), surface: "openai", modes: unary, routeOrder: routeOCR, offers: vendorOffer},
	{operation: wire.OCR.Operation(), surface: "native", modes: unary},
	{operation: wire.Search.Operation(), surface: "openai", modes: unary, routeOrder: routeSearch, offers: vendorOffer},
	{operation: wire.Search.Operation(), surface: "native", modes: unary},
	{operation: wire.ImageGeneration.Operation(), surface: "openai", modes: generating, offers: []offer{
		{kinds: openAIKinds},
		{modes: unary, kinds: []Kind{KindVertexAI, KindBedrock}},
	}},
	{operation: wire.ImageEdit.Operation(), surface: "openai", modes: generating, offers: openAIOffer},
	{operation: wire.Speech.Operation(), surface: "openai", modes: generating, offers: openAIOffer},
	{operation: wire.Transcription.Operation(), surface: "openai", modes: generating, offers: openAIOffer},
	{operation: wire.ImageVariation.Operation(), surface: "openai", modes: unary, offers: openAIOffer},
	{operation: wire.VideoList.Operation(), surface: "openai", modes: unary, offers: openAIOffer},
	{operation: wire.VideoGet.Operation(), surface: "openai", modes: unary, offers: openAIOffer},
	{operation: wire.VideoContent.Operation(), surface: "openai", modes: unary, offers: openAIOffer},
	{operation: wire.VideoDelete.Operation(), surface: "openai", modes: unary, offers: openAIOffer},
	{operation: wire.VideoCreate.Operation(), surface: "openai", modes: asynchronous, offers: openAIOffer},
	{operation: wire.Batch.Operation(), surface: "openai", modes: unary, routeOrder: routeBatch, offers: []offer{
		{kinds: []Kind{KindGemini}, vendors: []string{vendors.DefaultFor(string(KindGemini))}},
		{kinds: []Kind{KindOpenAI, KindAzureOpenAI}},
		{kinds: []Kind{KindOpenAICompatible}, batchAPI: true},
	}},
	{operation: wire.AnthropicBatch.Operation(), surface: "anthropic", modes: unary, offers: []offer{{kinds: []Kind{KindAnthropic}}}},
	{operation: wire.Realtime.Operation(), surface: "openai", modes: realtime, routeOrder: routeRealtime, offers: []offer{{kinds: []Kind{KindOpenAI, KindAzureOpenAI}}}},
	{operation: wire.Realtime.Operation(), surface: "openai", modes: webRTC, offers: []offer{{kinds: []Kind{KindOpenAI}}}},
	{operation: wire.GeminiLive.Operation(), surface: "gemini", modes: realtime},
	{operation: wire.NativeDuplex.Operation(), surface: "native", modes: realtime},
	{operation: wire.OperationGeneration, surface: "bedrock", modes: generating},
	{operation: wire.BedrockInvoke.Operation(), surface: "bedrock", modes: generating, routeOrder: routeBedrockInvoke, offers: []offer{{kinds: []Kind{KindBedrock}}}},
	{operation: wire.OperationGeneration, surface: "native", modes: generating},
	{operation: wire.CloudBatch.Operation(), surface: "native", modes: unary},
	{operation: wire.GeminiDecisions.Operation(), surface: "gemini", modes: unary},
	{operation: wire.SystemOne.Operation(), surface: "native", modes: unary},
	{operation: "agent_resource", surface: "gemini", modes: unary},
	{operation: "vector_store", surface: "openai", modes: unary},
	{operation: "conversation", surface: "openai", modes: unary},
	{operation: "container", surface: "openai", modes: unary},
	{operation: "eval", surface: "openai", modes: unary},
	{operation: "retrieval", surface: "openai", modes: unary},
	{operation: "fine_tuning", surface: "openai", modes: unary},
	{operation: "fine_tuning", surface: "native", modes: unary},
	{operation: "skill", surface: "anthropic", modes: unary},
	{operation: "context_cache", surface: "gemini", modes: unary},
	{operation: wire.Passthrough.Operation(), routeOrder: routePassthrough},
}

func CapabilityVocabulary() []Capability {
	var capabilities []Capability
	for _, group := range capabilityGroups {
		for _, mode := range group.modes {
			capabilities = append(capabilities, Capability{Operation: group.operation, Surface: group.surface, Mode: mode})
		}
	}
	return capabilities
}

func SupportedOperations() []string {
	var operations [routeOperationLimit]string
	for _, group := range capabilityGroups {
		if group.routeOrder != routeExcluded {
			operations[group.routeOrder] = group.operation
		}
	}
	return slices.Concat(operations[routeGeneration:routeMedia], vendors.MediaOperations(), operations[routeMedia+1:])
}

var groupsByOperation, capabilitySurfaces, capabilityModes = indexCapabilityGroups()

func indexCapabilityGroups() (map[string][]capabilityGroup, map[string]struct{}, map[string]struct{}) {
	groups := make(map[string][]capabilityGroup)
	surfaces := make(map[string]struct{})
	modes := make(map[string]struct{})
	for _, group := range capabilityGroups {
		if len(group.offers) > 0 {
			groups[group.operation] = append(groups[group.operation], group)
		}
		if group.surface != "" {
			surfaces[group.surface] = struct{}{}
		}
		for _, mode := range group.modes {
			modes[mode] = struct{}{}
		}
	}
	return groups, surfaces, modes
}

func (g capabilityGroup) serves(kind Kind, vendor, surface, mode string) bool {
	return slices.ContainsFunc(g.offers, func(o offer) bool {
		if !o.allSurfaces && g.surface != surface {
			return false
		}
		if o.modes != nil {
			return slices.Contains(o.modes, mode) && o.serves(kind, vendor)
		}
		return slices.Contains(g.modes, mode) && o.serves(kind, vendor)
	})
}

func (o offer) serves(kind Kind, vendor string) bool {
	if o.kinds != nil && !slices.Contains(o.kinds, kind) || o.vendors != nil && !slices.Contains(o.vendors, vendor) {
		return false
	}
	if _, served := vendors.BatchAPIFor(vendor); o.batchAPI && !served {
		return false
	}
	if !o.vendorKind {
		return true
	}
	connector, known := vendors.Kind(vendor)
	return known && Kind(connector) == kind
}

func Supports(kind Kind, vendor, operation, surface, mode string) bool {
	if retained.Operation(operation) {
		return (operation != "agent_resource" || vendor == vendors.DefaultFor(string(KindGemini))) && retained.Supports(string(kind), operation, surface, mode)
	}
	if _, known := capabilitySurfaces[surface]; !known {
		return false
	}
	generates := operation == "generation" && slices.Contains(generating, mode)
	if surface == "native" {
		if matched, supported := supportsNativeSurface(kind, vendor, operation, mode, generates); matched {
			return supported
		}
	}
	if _, known := capabilityModes[mode]; !known {
		return false
	}
	if matched, supported := supportsSpecialKind(kind, vendor, operation, surface, generates); matched {
		return supported
	}
	return supportsReviewedOffer(kind, vendor, operation, surface, mode)
}

func supportsNativeSurface(kind Kind, vendor, operation, mode string, generates bool) (matched, supported bool) {
	cloud := slices.Contains(nativeClouds, kind) && vendors.DefaultFor(string(kind)) == vendor
	switch operation {
	case "batch":
		return true, mode == "unary" && cloud
	case "realtime":
		nativeHost := kind == KindOpenAICompatible && vendor == "xai" || cloud
		return true, mode == "realtime" && nativeHost && vendors.Serves(vendor, operation)
	case "generation":
		nativeGen := kind == KindPlugin || kind == KindOpenAICompatible && (vendors.Speaks(vendor, "mistral-fim") || vendors.Speaks(vendor, "cohere-chat-v2"))
		return true, generates && nativeGen
	default:
		return false, false
	}
}

func supportsSpecialKind(kind Kind, vendor, operation, surface string, generates bool) (matched, supported bool) {
	switch kind {
	case KindPlugin:
		return true, generates && surface != "bedrock"
	case KindSageMaker:
		return true, generates && surface == "openai" && vendors.Serves(vendor, operation)
	case KindWatsonx:
		return true, generates && surface != "bedrock" && vendors.Serves(vendor, operation)
	default:
		return false, false
	}
}

func supportsReviewedOffer(kind Kind, vendor, operation, surface, mode string) bool {
	if !slices.Contains(reviewed, kind) {
		return false
	}
	if kind == KindOpenAICompatible && !supportsOpenAICompatible(vendor, operation, surface) {
		return false
	}
	if surface == "bedrock" && kind != KindBedrock {
		return false
	}
	if (mode == "realtime" || mode == "webrtc") && (surface != "openai" || operation != "realtime") {
		return false
	}
	if !vendors.Serves(vendor, operation) {
		return false
	}
	if vendors.MediaWire(vendor, operation) != "" {
		connector, _ := vendors.Kind(vendor)
		creates := operation == "video_create" && mode == "async"
		return Kind(connector) == kind && surface == "openai" && (mode == "unary" || creates)
	}
	return slices.ContainsFunc(groupsByOperation[operation], func(g capabilityGroup) bool { return g.serves(kind, vendor, surface, mode) })
}

func supportsOpenAICompatible(vendor, operation, surface string) bool {
	switch surface {
	case "openai":
		return operation != "generation" || vendors.Speaks(vendor, "openai-chat") || vendors.Speaks(vendor, "openai-responses")
	case "anthropic", "gemini":
		return operation == "token_count" || operation == "generation" && vendors.Speaks(vendor, "openai-chat")
	default:
		return false
	}
}

var (
	retrievalKinds          = []Kind{KindBedrock, KindVertexAI, KindAzureAISearch}
	withoutRetainedFamilies = []string{
		"gemini-live", "gemini-interactions", vertexBatchProfile, BedrockBatchProfile,
		"mistral-fim", "xai-realtime", "vertex-realtime", "bedrock-realtime",
	}
)

func (c Config) Supports(operation, surface, mode string) bool {
	switch {
	case c.RetrievalBackend() != "":
		return operation == "retrieval" && surface == "openai" && mode == "unary"
	case operation == "retrieval" && slices.Contains(retrievalKinds, c.Kind):
		return false
	case operation == "agent_resource":
		return c.selects("gemini-agents") && retained.Supports(string(c.Kind), operation, surface, mode)
	case retained.Operation(operation):
		return !slices.Contains(withoutRetainedFamilies, c.ProfileID) && retained.Supports(string(c.Kind), operation, surface, mode)
	case operation == "batch":
		return mode == "unary" && c.servesBatches(surface)
	}
	p, err := c.profile()
	if err != nil || !slices.Contains(p.Operations, operation) {
		return false
	}
	if c.Kind == KindPlugin {
		return Supports(c.Kind, c.VendorID, operation, surface, mode)
	}
	return c.servesThrough(p, operation, surface, mode)
}

func (c Config) selects(profileID string) bool {
	p, err := c.profile()
	return err == nil && p.ID == profileID
}

func (c Config) servesBatches(surface string) bool {
	switch surface {
	case "native":
		return c.Kind == KindVertexAI && c.selects(vertexBatchProfile) || c.Kind == KindBedrock && c.selects(BedrockBatchProfile)
	case "openai":
		return c.SupportsFilesBatches()
	case "anthropic":
		return c.Kind == KindAnthropic && c.selects("anthropic-messages")
	case "gemini":
		return c.Kind == KindGemini && c.selects("gemini-generation")
	}
	return false
}

func (c Config) servesThrough(p Profile, operation, surface, mode string) bool {
	if family, ok := generationFamily(p.OperationDialect("generation")); ok && family.Surface() == "native" && operation == "generation" {
		return surface == "native" && (mode == "unary" || mode == "streaming") && vendors.Serves(c.VendorID, operation)
	}
	if c.Kind == KindOpenAICompatible && operation == "generation" && surface != "openai" && p.OperationDialect(operation) != "openai-chat" {
		return false
	}
	switch p.Dialect {
	case "gemini-interactions":
		return operation == "generation" && surface == "gemini" && (mode == "unary" || mode == "streaming")
	case "gemini-live":
		return operation == "realtime" && surface == "gemini" && mode == "realtime"
	case "xai-realtime", "vertex-realtime", "bedrock-realtime":
		return operation == "realtime" && surface == "native" && mode == "realtime"
	}
	codec, ok := registry.Lookup(p.OperationDialect(operation))
	if ok && codec.Operation.ID == operation {
		_, dedicated := registry.Lookup(p.Dialect)
		if registry.Catalog().SupportsTarget(codec.Identity, surface, mode) {
			return dedicated || vendors.Serves(c.VendorID, operation)
		}
		if dedicated {
			return false
		}
	}
	return Supports(c.Kind, c.VendorID, operation, surface, mode)
}

func (c Config) SupportsRetainedResponses() bool {
	switch c.Kind {
	case KindAzureOpenAI:
		return true
	case KindOpenAI:
		endpoint := strings.TrimSuffix(strings.TrimSpace(c.Endpoint), "/")
		return endpoint == "" || endpoint == openAIEndpoint
	}
	return false
}

func (c Config) SupportsFilesBatches() bool {
	switch c.Kind {
	case KindAzureOpenAI:
		return true
	case KindOpenAI:
		return c.SupportsRetainedResponses()
	case KindOpenAICompatible:
		_, ok := c.vendorBatchAdapter()
		return ok
	case KindGemini:
		return c.selects("gemini-generation")
	}
	return false
}

func (c Config) NativeOpenAI() bool { return c.Kind == KindOpenAI || c.Kind == KindAzureOpenAI }

func (c Config) CountsCachedContents() bool { return c.Kind == KindGemini }
