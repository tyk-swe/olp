package connectors

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operations/registry"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

type DefaultSet struct {
	Dialect       string                     `json:"dialect"`
	Values        map[string]json.RawMessage `json:"values,omitempty" httpwire:"nonnull"`
	NativeOptions map[string]json.RawMessage `json:"native_options,omitempty" httpwire:"nonnull"`
}

type Binding struct {
	Model         string                `json:"model,omitempty"`
	Deployment    string                `json:"deployment,omitempty"`
	PrincipalID   string                `json:"principal_id,omitempty"`
	Snapshot      string                `json:"snapshot,omitempty"`
	Region        string                `json:"region,omitempty"`
	ResourceScope string                `json:"resource_scope,omitempty"`
	Defaults      map[string]DefaultSet `json:"defaults,omitempty"`
}

type DefaultProvenance struct {
	Pointer string `json:"pointer"`
	Source  string `json:"source"`
	Dialect string `json:"dialect"`
}

func defaultFields(dialect, operation string) []string {
	if codec, ok := registry.Lookup(dialect); ok && codec.Operation.ID == operation {
		return slices.Sorted(maps.Keys(codec.Defaults))
	}
	switch operation {
	case "generation":
		switch dialect {
		case "openai-completions":
			return strings.Fields("temperature top_p max_tokens frequency_penalty presence_penalty logit_bias seed stop stream_options n echo best_of logprobs")
		case "openai-chat":
			return strings.Fields("temperature top_p max_tokens max_completion_tokens frequency_penalty presence_penalty logit_bias seed stop response_format tools tool_choice parallel_tool_calls stream_options n reasoning_effort service_tier verbosity logprobs top_logprobs")
		case "openai-responses":
			return strings.Fields("temperature top_p max_output_tokens reasoning text tools tool_choice parallel_tool_calls truncation service_tier")
		case "anthropic-messages":
			return strings.Fields("max_tokens temperature top_p top_k stop_sequences thinking output_config tools tool_choice service_tier")
		case "gemini-generate-content":
			return strings.Fields("generationConfig tools toolConfig safetySettings")
		case "bedrock-converse":
			return strings.Fields("inferenceConfig additionalModelRequestFields toolConfig additionalModelResponseFieldPaths")
		}
	case "embeddings":
		switch dialect {
		case "gemini-embeddings":
			return strings.Fields("outputDimensionality taskType title")
		case "vertex-embeddings":
			return []string{"parameters"}
		case "bedrock-embeddings":
			return strings.Fields("dimensions normalize embeddingTypes")
		}
		return strings.Fields("dimensions encoding_format")
	case "rerank":
		return strings.Fields("top_n return_documents max_chunks_per_doc truncation")
	case "image_generation", "image_edit", "image_variation":
		return strings.Fields("size quality n response_format style output_format output_compression background moderation")
	case "speech":
		return strings.Fields("voice response_format speed instructions stream_format")
	case "translation":
		return strings.Fields("prompt response_format temperature")
	case "transcription":
		return strings.Fields("language response_format temperature timestamp_granularities chunking_strategy")
	case "video_create":
		return strings.Fields("seconds size")
	}
	return nil
}

func reservedOption(operation, name string) bool {
	if name == "background" && (operation == "image_generation" || operation == "image_edit") {
		return false
	}
	if name == "" || len(name) > 128 || strings.HasPrefix(name, "/") || strings.ContainsAny(name, "\x00\r\n") {
		return true
	}
	switch strings.ToLower(name) {
	case "model", "stream", "messages", "input", "contents", "system", "systeminstruction", "generatecontentrequest", "routing", "provider", "route", "headers", "query", "url", "base_url", "endpoint", "authorization", "api_key", "credential", "credentials", "previous_response_id", "conversation", "background", "store", "file", "file_id", "input_file_id", "image", "mask", "anthropic_version", "cachedcontent", "private_key", "client_key_pem", "client_certificate_pem", "proxy_password", "proxy_username":
		return true
	}
	return false
}

func validateDefaultSet(p Profile, operation string, defaults DefaultSet) error {
	if !slices.Contains(p.Operations, operation) || defaults.Dialect != p.OperationDialect(operation) {
		return errors.New("defaults must name an operation and dialect owned by the selected profile")
	}
	if len(defaults.Values)+len(defaults.NativeOptions) > 64 {
		return errors.New("use at most 64 operation defaults")
	}
	for name, raw := range defaults.Values {
		if p.ID == "tgi-completions" && !slices.Contains(tgiCompletionFields, name) {
			return fmt.Errorf("TGI completions do not implement %s", name)
		}
		if !slices.Contains(defaultFields(defaults.Dialect, operation), name) {
			return fmt.Errorf("control %s is outside the operation/dialect schema; explicit extensions belong in native_options", name)
		}
		if _, collision := defaults.NativeOptions[name]; collision {
			return fmt.Errorf("control %s collides with native_options", name)
		}
		if err := validateDialectDefaultValue(defaults.Dialect, operation, name, raw); err != nil {
			return err
		}
	}
	for name, raw := range defaults.NativeOptions {
		if p.ID == "tgi-completions" && !slices.Contains(tgiCompletionFields, name) {
			return fmt.Errorf("TGI completions do not implement %s", name)
		}
		if err := validateDialectDefaultValue(defaults.Dialect, operation, name, raw); err != nil {
			return err
		}
	}
	for _, pair := range [][2]string{{"max_tokens", "max_completion_tokens"}, {"dimensions", "output_dimension"}} {
		if _, one := defaults.Values[pair[0]]; one {
			if _, other := defaults.Values[pair[1]]; other {
				return fmt.Errorf("defaults contain conflicting controls %s and %s", pair[0], pair[1])
			}
		}
	}
	return nil
}

func validateDialectDefaultValue(dialect, operation, name string, raw json.RawMessage) error {
	if dialect == "openai-completions" {
		if reservedOption(operation, name) || name == "prompt" || name == "suffix" || len(raw) == 0 || len(raw) > 256<<10 {
			return errors.New("completion default is outside its contract")
		}
		fields := map[string]json.RawMessage{"model": json.RawMessage(`"defaults-check"`), "prompt": json.RawMessage(`"check"`), name: raw}
		body, err := json.Marshal(fields)
		if err != nil {
			return err
		}
		_, err = openai.Parse(wire.Completions, body)
		return err
	}

	if codec, ok := registry.Lookup(dialect); ok {
		if field, present := codec.Defaults[name]; present && field.Validate != nil {
			if len(raw) == 0 || len(raw) > 256<<10 {
				return errors.New("operation default exceeds its bounded schema")
			}
			doc, err := oif.ParseJSON(raw, oif.Limits{MaxBytes: 256 << 10})
			if err != nil {
				return errors.New("operation default is ambiguous or malformed")
			}
			if field.Validate(doc.Root()) != nil {
				return errors.New("operation default violates the registered native schema")
			}
			return nil
		}
	}
	return validateDefaultValue(operation, name, raw)
}

func defaultControlKind(operation, name string) string {
	if name == "response_format" && operation != "generation" {
		return "string"
	}
	switch name {
	case "temperature", "top_p", "frequency_penalty", "presence_penalty", "speed":
		return "number"
	case "max_tokens", "max_completion_tokens", "max_output_tokens", "dimensions", "output_dimension", "n", "top_n", "top_k":
		return "integer"
	case "parallel_tool_calls", "logprobs", "return_documents", "autoTruncate", "normalize":
		return "boolean"
	case "tools", "safetySettings", "stop_sequences", "embeddingTypes", "additionalModelResponseFieldPaths", "timestamp_granularities":
		return "array"
	case "response_format", "reasoning", "text", "thinking", "output_config", "generationConfig", "toolConfig", "inferenceConfig", "additionalModelRequestFields", "parameters", "stream_options":
		return "object"
	default:
		return "string"
	}
}

func validateDefaultValue(operation, name string, raw json.RawMessage) error {
	if reservedOption(operation, name) || len(raw) == 0 || len(raw) > 256<<10 {
		return fmt.Errorf("default %s is reserved, malformed or exceeds 256 KiB", name)
	}
	if _, err := oif.ParseJSON(raw, oif.Limits{MaxBytes: 256 << 10}); err != nil {
		return fmt.Errorf("default %s is malformed or ambiguous", name)
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil
	}
	if operation == "image_generation" && name == "output_compression" {
		var compression int64
		if json.Unmarshal(raw, &compression) != nil {
			return errors.New("image generation output_compression must be an integer or native null")
		}
		return nil
	}
	if operation == "translation" && name == "prompt" {
		var prompt string
		if json.Unmarshal(raw, &prompt) != nil {
			return errors.New("audio translation prompt must be a string")
		}
	}
	if name == "response_format" && operation != "generation" {
		var format string
		if json.Unmarshal(raw, &format) != nil {
			return errors.New("media response_format must be a string or native null")
		}
		if operation == "translation" && !wire.ValidTranslationResponseFormat(format) {
			return errors.New("audio translation response_format is not supported")
		}
		return nil
	}
	if name == "timestamp_granularities" {
		return nil
	}
	switch defaultControlKind(operation, name) {
	case "number":
		var number json.Number
		first := bytes.TrimSpace(raw)[0]
		if (first < '0' || first > '9') && first != '-' || json.Unmarshal(raw, &number) != nil {
			return fmt.Errorf("default %s must be a number or native null", name)
		}
		if operation == "translation" && name == "temperature" {
			value, err := number.Float64()
			if err != nil || value < 0 || value > 1 {
				return errors.New("audio translation temperature must be between 0 and 1")
			}
		}
	case "integer":
		var number int64
		if json.Unmarshal(raw, &number) != nil || number < 1 {
			return fmt.Errorf("default %s must be a positive integer or native null", name)
		}
	case "boolean":
		var boolean bool
		if json.Unmarshal(raw, &boolean) != nil {
			return fmt.Errorf("default %s must be a boolean or native null", name)
		}
	case "array":
		var array []json.RawMessage
		if json.Unmarshal(raw, &array) != nil || array == nil {
			return fmt.Errorf("default %s must be an atomic array", name)
		}
	case "object":
		var object map[string]json.RawMessage
		if json.Unmarshal(raw, &object) != nil || object == nil {
			return fmt.Errorf("default %s must be an atomic object", name)
		}
	}
	return nil
}

func (c Config) validateDefaultsAndBindings(p Profile) error {
	for operation, defaults := range c.OperationDefaults {
		if err := validateDefaultSet(p, operation, defaults); err != nil {
			return err
		}
	}
	if len(c.Bindings) > 2000 {
		return errors.New("use at most 2000 serving bindings")
	}
	for name, binding := range c.Bindings {
		if !ModelValid(c.Kind, name) || binding.Model != "" && !c.ValidModel(binding.Model) || binding.Deployment != "" && !ModelValid(c.Kind, binding.Deployment) {
			return errors.New("serving binding model or deployment is invalid")
		}
		if binding.Model != "" && binding.Deployment != "" {
			return errors.New("a binding cannot provide both model and deployment")
		}
		if binding.Deployment != "" && c.Kind != KindAzureOpenAI {
			return errors.New("deployment bindings belong to Azure hosting")
		}
		if binding.Region != "" && binding.Region != c.CloudRegion {
			return errors.New("binding region differs from the connection region")
		}
		for _, value := range []string{binding.PrincipalID, binding.Snapshot, binding.ResourceScope} {
			if len(value) > 512 || strings.ContainsAny(value, "\r\n\x00") {
				return errors.New("serving identity field is invalid")
			}
		}
		for operation, defaults := range binding.Defaults {
			if err := validateDefaultSet(p, operation, defaults); err != nil {
				return err
			}
		}
		var metadata struct {
			Deployment string `json:"deployment"`
		}
		_ = json.Unmarshal(c.Models[name], &metadata)
		if metadata.Deployment != "" && (binding.Model != "" || binding.Deployment != "") {
			return errors.New("serving binding collides with a deployment in model metadata")
		}
		operations := map[string]bool{}
		for op := range c.OperationDefaults {
			operations[op] = true
		}
		for op := range binding.Defaults {
			operations[op] = true
		}
		for op := range operations {
			provider, model := c.OperationDefaults[op], binding.Defaults[op]
			for key := range provider.Values {
				if _, exists := model.NativeOptions[key]; exists {
					return fmt.Errorf("native option %s collides with a provider control", key)
				}
			}
			for key := range provider.NativeOptions {
				if _, exists := model.Values[key]; exists {
					return fmt.Errorf("binding control %s collides with a provider native option", key)
				}
			}
		}
	}
	return nil
}

func (c Config) DefaultsFor(operation, model string) (map[string]json.RawMessage, []DefaultProvenance, error) {
	if c.compiled != nil {
		if cd, ok := c.compiled.bindingDefaults[defaultsKey{operation: operation, model: model}]; ok {
			out, provenance := cd.clone()
			return out, provenance, nil
		}
		if cd, ok := c.compiled.operationDefaults[operation]; ok {
			out, provenance := cd.clone()
			return out, provenance, nil
		}
		return map[string]json.RawMessage{}, []DefaultProvenance{}, nil
	}
	p, err := c.profile()
	if err != nil {
		return nil, nil, err
	}
	if err := c.validateDefaultsAndBindings(p); err != nil {
		return nil, nil, err
	}
	return mergeDefaults(p, operation, c.OperationDefaults[operation], c.Bindings[model].Defaults[operation])
}

func mergeDefaults(p Profile, operation string, providerDefaults, binding DefaultSet) (map[string]json.RawMessage, []DefaultProvenance, error) {
	out := map[string]json.RawMessage{}
	origins := map[string]string{}
	bindingSetsChatLimit := binding.Dialect == "openai-chat" && (binding.Values["max_tokens"] != nil || binding.Values["max_completion_tokens"] != nil)
	var scopes = []struct {
		source string
		value  DefaultSet
	}{{"provider_default", providerDefaults}, {"binding_default", binding}}
	for _, scope := range scopes {
		for name, value := range scope.value.Values {
			if bindingSetsChatLimit && scope.source == "provider_default" && (name == "max_tokens" || name == "max_completion_tokens") {
				continue
			}
			out[name], origins[name] = bytes.Clone(value), scope.source
		}
		for name, value := range scope.value.NativeOptions {
			// Across scopes, a native option cannot shadow a shared control.
			for _, other := range scopes {
				if _, collision := other.value.Values[name]; collision {
					return nil, nil, fmt.Errorf("native option %s collides with a configured control", name)
				}
			}
			out[name], origins[name] = bytes.Clone(value), scope.source+"_native_option"
		}
	}
	names := slices.Sorted(maps.Keys(out))
	provenance := make([]DefaultProvenance, 0, len(names))
	for _, name := range names {
		pointer := "/" + strings.ReplaceAll(strings.ReplaceAll(name, "~", "~0"), "/", "~1")
		provenance = append(provenance, DefaultProvenance{Pointer: pointer, Source: origins[name], Dialect: p.OperationDialect(operation)})
	}
	return out, provenance, nil
}
