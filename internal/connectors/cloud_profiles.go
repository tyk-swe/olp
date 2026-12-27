package connectors

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/vendors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

type Endpoints struct {
	Bedrock func(region string, discovery bool) (string, error)
}

func (e Endpoints) bedrock(region string, discovery bool) (string, error) {
	if e.Bedrock == nil {
		return "", errors.New("Bedrock endpoint resolution unavailable")
	}
	return e.Bedrock(region, discovery)
}

func (e Endpoints) bedrockAgentRuntime(region, base string) (string, error) {
	runtime, err := e.bedrock(region, false)
	if err != nil || base != runtime {
		return "", errors.New("Bedrock rerank needs the region's default Bedrock Runtime endpoint")
	}
	return bedrockAgentRuntimeOrigin(runtime) + "/rerank", nil
}

func bedrockAgentRuntimeOrigin(runtime string) string {
	return strings.Replace(runtime, "://bedrock-runtime.", "://bedrock-agent-runtime.", 1)
}

func (c Config) BedrockModelARN(model string) string {
	if strings.HasPrefix(model, "arn:") {
		return model
	}
	partition := "aws"
	switch {
	case strings.HasPrefix(c.CloudRegion, "cn-"):
		partition = "aws-cn"
	case strings.HasPrefix(c.CloudRegion, "us-gov-"):
		partition = "aws-us-gov"
	}
	return "arn:" + partition + ":bedrock:" + c.CloudRegion + "::foundation-model/" + model
}

func (c Config) ValidateBedrockDuplex() error {
	if err := c.ValidateProfile(); err != nil {
		return err
	}
	if c.Hosting() != "bedrock-nova-sonic" {
		return errors.New("provider profile does not support Bedrock bidirectional streaming")
	}
	if !cloudIdentifier.MatchString(c.CloudRegion) {
		return errors.New("Bedrock bidirectional streaming requires an AWS region")
	}
	return nil
}

func (e Endpoints) BedrockDuplexEndpoint(c Config) (string, error) {
	if err := c.ValidateBedrockDuplex(); err != nil {
		return "", err
	}
	if c.Endpoint != "" {
		return c.Endpoint, nil
	}
	return e.bedrock(c.CloudRegion, false)
}

var sagemakerName = regexp.MustCompile(`^[a-zA-Z0-9](-*[a-zA-Z0-9])*$`)

func sagemakerModelValid(model string) bool {
	parts := strings.Split(model, "/")
	if len(parts) > 2 {
		return false
	}
	for _, part := range parts {
		if len(part) > 63 || !sagemakerName.MatchString(part) {
			return false
		}
	}
	return true
}

func (e Endpoints) sageMakerEndpoint(region string) (string, error) {
	return e.awsEndpoint("runtime.sagemaker", "SageMaker AI Runtime", region)
}

func (e Endpoints) PollyEndpoint(region string) (string, error) {
	return e.awsEndpoint("polly", "Amazon Polly", region)
}

func (e Endpoints) awsEndpoint(host, service, region string) (string, error) {
	bedrock, err := e.bedrock(region, false)
	if err != nil {
		return "", err
	}
	domain, ok := strings.CutPrefix(bedrock, "https://bedrock-runtime."+region+".")
	if !ok || domain == "" || strings.Contains(domain, "/") {
		return "", fmt.Errorf("AWS region %s has no %s endpoint", region, service)
	}
	return "https://" + host + "." + region + "." + domain, nil
}

func sagemakerURL(base string, encodedWire wire.Format, model string) (string, error) {
	if encodedWire != wire.Chat {
		return "", errors.New("SageMaker endpoints serve the Chat Completions schema only")
	}
	endpoint, component, shared := strings.Cut(model, "/")
	path := "/endpoints/" + endpoint
	if shared {
		path += "/inference-components/" + component
	}
	return base + path + "/openai/v1/chat/completions", nil
}

func sagemakerBody(body []byte) []byte {
	return rewriteObject(body, func(fields map[string]json.RawMessage) {
		fields["model"] = json.RawMessage(`""`)
	})
}

func rewriteObject(body []byte, edit func(fields map[string]json.RawMessage)) []byte {
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil || fields == nil {
		return body
	}
	edit(fields)
	out, err := json.Marshal(fields)
	if err != nil {
		return body
	}
	return out
}

func (c Config) Rejection(status int, headers http.Header, body []byte) (int, *wire.UpstreamError) {
	if c.Kind == KindSageMaker && status == http.StatusFailedDependency {
		var modelError struct {
			OriginalStatusCode int
			OriginalMessage    string
		}
		if json.Unmarshal(body, &modelError) == nil && modelError.OriginalStatusCode >= 400 && modelError.OriginalStatusCode <= 599 {
			return modelError.OriginalStatusCode, openai.ParseErrorBody([]byte(modelError.OriginalMessage))
		}
	}
	switch c.errorFormat() {
	case vendors.ErrorFormatAWSSmithy:
		return status, ParseBedrockError(headers, body)
	case vendors.ErrorFormatCohere:
		return status, parseCohereError(body)
	case vendors.ErrorFormatMistral:
		return status, parseMistralError(body)
	case vendors.ErrorFormatVoyage:
		return status, parseVoyageError(body)
	default:
		return status, openai.ParseErrorBody(body)
	}
}

func (c Config) errorFormat() vendors.ErrorFormat {
	if c.compiled != nil {
		return c.compiled.errorFormat
	}
	return c.errorFormatUncached()
}

func (c Config) errorFormatUncached() vendors.ErrorFormat {
	if format := c.directErrorFormat(); format != "" {
		return format
	}
	if c.VendorID != "" {
		return vendors.ErrorFormatOpenAI
	}
	if p, err := c.profile(); err == nil {
		return profileErrorFormat(p)
	}
	return vendors.ErrorFormatOpenAI
}

func (c Config) resolveErrorFormat(p Profile) vendors.ErrorFormat {
	if format := c.directErrorFormat(); format != "" {
		return format
	}
	if c.VendorID != "" {
		return vendors.ErrorFormatOpenAI
	}
	return profileErrorFormat(p)
}

func (c Config) directErrorFormat() vendors.ErrorFormat {
	if c.VendorID != "" {
		if format := vendors.ErrorFormatFor(c.VendorID); format != "" {
			return format
		}
	}
	return vendors.ErrorFormatFor(vendors.DefaultFor(string(c.Kind)))
}

func profileErrorFormat(p Profile) vendors.ErrorFormat {
	if p.vendor != "" {
		if format := vendors.ErrorFormatFor(p.vendor); format != "" {
			return format
		}
	}
	if format := dialectErrorFormat(p.Dialect); format != "" {
		return format
	}
	for _, dialect := range p.OperationDialects {
		if format := dialectErrorFormat(dialect); format != "" {
			return format
		}
	}
	return vendors.ErrorFormatOpenAI
}

func dialectErrorFormat(dialect string) vendors.ErrorFormat {
	if vendor, ok := vendors.SoleSpeaker(dialect); ok {
		if format := vendors.ErrorFormatFor(vendor); format != "" {
			return format
		}
	}
	switch dialect {
	case "cohere-embed-v2", "cohere-rerank-v2":
		return vendors.ErrorFormatFor("cohere-native-v2")
	case "voyage-embeddings", "voyage-rerank":
		return vendors.ErrorFormatFor("voyage")
	default:
		return vendors.ErrorFormatOpenAI
	}
}

func parseCohereError(body []byte) *wire.UpstreamError {
	var payload struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &payload) == nil && payload.Message != "" {
		return &wire.UpstreamError{Type: "upstream_error", Message: payload.Message}
	}
	return openai.ParseErrorBody(body)
}

func parseMistralError(body []byte) *wire.UpstreamError {
	var payload struct {
		Error   json.RawMessage `json:"error"`
		Errors  json.RawMessage `json:"errors"`
		Message json.RawMessage `json:"message"`
		Type    string          `json:"type"`
		Code    json.RawMessage `json:"code"`
		Detail  json.RawMessage `json:"detail"`
	}
	if json.Unmarshal(body, &payload) == nil {
		if len(payload.Error) > 0 || len(payload.Errors) > 0 {
			if stated := openai.ParseErrorBody(body); stated != nil {
				return stated
			}
		}
		code := rawErrorCode(payload.Code)
		errType := payload.Type
		message := ""
		if len(payload.Message) > 0 {
			var text string
			if json.Unmarshal(payload.Message, &text) == nil {
				message = text
			} else {
				var nested struct {
					Detail json.RawMessage `json:"detail"`
				}
				if json.Unmarshal(payload.Message, &nested) == nil && len(nested.Detail) > 0 {
					dt, dc, dm := parseDetailField(nested.Detail)
					errType = cmp.Or(errType, dt)
					code = cmp.Or(code, dc)
					message = dm
				}
			}
		}
		if message == "" && len(payload.Detail) > 0 {
			dt, dc, dm := parseDetailField(payload.Detail)
			errType = cmp.Or(errType, dt)
			code = cmp.Or(code, dc)
			message = dm
		}
		if message != "" || errType != "" || code != "" {
			return &wire.UpstreamError{
				Type:    cmp.Or(errType, "upstream_error"),
				Code:    code,
				Message: message,
			}
		}
	}
	return openai.ParseErrorBody(body)
}

func parseVoyageError(body []byte) *wire.UpstreamError {
	var payload struct {
		Detail json.RawMessage `json:"detail"`
	}
	if json.Unmarshal(body, &payload) == nil && len(payload.Detail) > 0 {
		if errType, code, message := parseDetailField(payload.Detail); message != "" || errType != "" || code != "" {
			return &wire.UpstreamError{
				Type:    cmp.Or(errType, "upstream_error"),
				Code:    code,
				Message: message,
			}
		}
	}
	return openai.ParseErrorBody(body)
}

func parseDetailField(raw json.RawMessage) (errType, code, message string) {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return "", "", text
	}
	type detailEntry struct {
		Type    string          `json:"type"`
		Code    json.RawMessage `json:"code"`
		Message string          `json:"message"`
		Msg     string          `json:"msg"`
	}
	var entry detailEntry
	if json.Unmarshal(raw, &entry) == nil {
		return entry.Type, rawErrorCode(entry.Code), cmp.Or(entry.Message, entry.Msg)
	}
	var entries []detailEntry
	if json.Unmarshal(raw, &entries) == nil && len(entries) > 0 {
		first := entries[0]
		return first.Type, rawErrorCode(first.Code), cmp.Or(first.Message, first.Msg)
	}
	return "", "", ""
}

func rawErrorCode(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		return ""
	}
	return trimmed
}

// ParseBedrockError parses an AWS Bedrock Smithy restJson1 HTTP error response
// from its headers and body, falling back to standard JSON error envelopes.
func ParseBedrockError(headers http.Header, body []byte) *wire.UpstreamError {
	code := normalizeBedrockErrorCode(headers.Get("X-Amzn-Errortype"))
	var payload struct {
		Message      string `json:"message"`
		MessageUpper string `json:"Message"`
		Type         string `json:"__type"`
	}
	if json.Unmarshal(body, &payload) == nil {
		if code == "" {
			code = normalizeBedrockErrorCode(payload.Type)
		}
		if message := cmp.Or(payload.Message, payload.MessageUpper); message != "" {
			return &wire.UpstreamError{Type: "upstream_error", Code: code, Message: message}
		}
	}
	if stated := openai.ParseErrorBody(body); stated != nil {
		if code != "" && stated.Code == "" {
			stated.Code = code
		}
		return stated
	}
	if code != "" {
		return &wire.UpstreamError{Type: "upstream_error", Code: code}
	}
	return nil
}

func normalizeBedrockErrorCode(raw string) string {
	code := strings.TrimSpace(raw)
	if before, _, ok := strings.Cut(code, ":"); ok {
		code = before
	}
	if i := strings.LastIndex(code, "#"); i >= 0 {
		code = code[i+1:]
	}
	return strings.TrimSpace(code)
}

const (
	vertexAI   = "aiplatform"
	documentAI = "documentai"
)

func googleHost(service, region string) string {
	switch {
	case region == "global":
		return service + ".googleapis.com"
	case service == vertexAI && (region == "us" || region == "eu"):
		return service + "." + region + ".rep.googleapis.com"
	}
	return region + "-" + service + ".googleapis.com"
}

func vertexResource(project, region string) string {
	return "projects/" + project + "/locations/" + region
}

func googleLocation(service, region, project string) string {
	return "https://" + googleHost(service, region) + "/v1/" + vertexResource(project, region)
}

func (c Config) VertexDestination(u *url.URL) bool {
	if u == nil || u.Hostname() == "" || u.User != nil || u.Opaque != "" || (u.Scheme != "https" && u.Scheme != "wss") {
		return false
	}
	base := c.Endpoint
	if base == "" {
		base = (Endpoints{}).DefaultProfileEndpoint(KindVertexAI, c.ProfileID, c.CloudRegion, c.CloudProject)
	}
	expected, err := url.Parse(base)
	return err == nil && strings.EqualFold(u.Hostname(), expected.Hostname()) && cmp.Or(u.Port(), "443") == cmp.Or(expected.Port(), "443")
}

const watsonxVersion = "2025-10-25"

var watsonxModel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]*(/[A-Za-z0-9][A-Za-z0-9._:-]*)*$`)

func watsonxModelValid(model string) bool {
	return len(model) <= 256 && watsonxModel.MatchString(model) && !strings.Contains(model, "..")
}

func watsonxURL(base, apiVersion string, encodedWire wire.Format, stream bool) (string, error) {
	if encodedWire != wire.Chat {
		return "", errors.New("watsonx serves its chat API only")
	}
	path := "/ml/v1/text/chat"
	if stream {
		path += "_stream"
	}
	return base + path + "?version=" + url.QueryEscape(WatsonxVersion(apiVersion)), nil
}

func WatsonxVersion(configured string) string {
	if configured == "" {
		return watsonxVersion
	}
	return configured
}

func watsonxBody(body []byte, project string) []byte {
	return rewriteObject(body, func(fields map[string]json.RawMessage) {
		if model, named := fields["model"]; named {
			fields["model_id"] = model
			delete(fields, "model")
		}
		fields["project_id"], _ = json.Marshal(project)
		// The address selects streaming, and every stream reports its usage.
		delete(fields, "stream")
		delete(fields, "stream_options")
		// watsonx keeps tool_choice for a named function and spells the modes
		// none, auto and required as tool_choice_option.
		if choice := fields["tool_choice"]; len(choice) > 0 && choice[0] == '"' {
			fields["tool_choice_option"] = choice
			delete(fields, "tool_choice")
		}
	})
}

func watsonxResult(body []byte, object string) (result []byte, usage bool) {
	result = rewriteObject(body, func(fields map[string]json.RawMessage) {
		if model, named := fields["model_id"]; named {
			if _, present := fields["model"]; !present {
				fields["model"] = model
			}
			delete(fields, "model_id")
		}
		delete(fields, "created_at")
		delete(fields, "system")
		if _, typed := fields["object"]; !typed {
			fields["object"] = json.RawMessage(strconv.Quote(object))
		}
		usage = len(fields["usage"]) > 0 && string(fields["usage"]) != "null"
	})
	return result, usage
}

type watsonxStream struct {
	events   *sse.Decoder
	pending  []byte
	terminal bool
	done     bool
}

func (s *watsonxStream) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for len(s.pending) == 0 {
		if s.done {
			return 0, io.EOF
		}
		frame, err := s.events.Next()
		switch {
		case err == io.EOF:
			s.done = true
			if s.terminal {
				s.pending = []byte("data: [DONE]\n\n")
			}
			continue
		case err != nil:
			return 0, err
		case frame.Event != nil && *frame.Event == "error":
			if stated := openai.ParseErrorBody([]byte(frame.Data)); stated != nil {
				return 0, stated
			}
			return 0, &wire.UpstreamError{Message: "watsonx stream failed"}
		case frame.Data == "[DONE]":
			s.done = true
			s.pending = []byte("data: [DONE]\n\n")
			continue
		}
		chunk, usage := watsonxResult([]byte(frame.Data), "chat.completion.chunk")
		s.terminal = s.terminal || usage
		s.pending = sse.Frame{Data: string(chunk)}.Encode()
	}
	n := copy(p, s.pending)
	s.pending = s.pending[n:]
	return n, nil
}
