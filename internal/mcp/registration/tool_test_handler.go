package registration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/mcp/upstream"
	"github.com/tyk-swe/olp/internal/routing"
)

const (
	toolTestModeValidate = "validate"
	toolTestModeLive     = "live"
	toolTestTimeout      = 20 * time.Second
)

type toolTestRequest struct {
	ToolName  string          `json:"tool_name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Mode      string          `json:"mode,omitempty"`
}

func (r *toolTestRequest) normalizeAndValidate() error {
	r.ToolName = strings.TrimSpace(r.ToolName)
	if r.ToolName == "" || len(r.ToolName) > 128 {
		return problem.Invalid("tool_name", "Supply a certified tool name between 1 and 128 characters.")
	}
	r.Mode = strings.TrimSpace(r.Mode)
	if r.Mode == "" {
		r.Mode = toolTestModeValidate
	}
	if r.Mode != toolTestModeValidate && r.Mode != toolTestModeLive {
		return problem.Invalid("mode", "Use either \"validate\" or \"live\".")
	}
	return nil
}

type toolTestResponse struct {
	ServerID          string                 `json:"server_id"`
	RevisionID        string                 `json:"revision_id"`
	Revision          int64                  `json:"revision"`
	ToolName          string                 `json:"tool_name"`
	Mode              string                 `json:"mode"`
	Valid             bool                   `json:"valid"`
	ValidationErrors  []string               `json:"validation_errors"`
	Executed          bool                   `json:"executed"`
	Status            string                 `json:"status"`
	LatencyMS         int64                  `json:"latency_ms"`
	IsError           bool                   `json:"is_error"`
	Content           []upstream.ToolContent `json:"content"`
	StructuredContent json.RawMessage        `json:"structured_content,omitempty"`
	ErrorCode         string                 `json:"error_code,omitempty"`
	ErrorMessage      string                 `json:"error_message,omitempty"`
}

type ToolTestResponse = toolTestResponse

func ExtractSchemaValidationErrors(err error) []string {
	return extractSchemaValidationErrors(err)
}

func (s *Server) ExecuteCertifiedTool(ctx context.Context, saved *Definition, toolName string, rawArgs json.RawMessage, mode string) (ToolTestResponse, error) {
	return s.executeToolTest(ctx, saved, toolTestRequest{
		ToolName:  toolName,
		Arguments: rawArgs,
		Mode:      mode,
	})
}

func (s *Server) upstreamDialer() upstream.Dial {
	if s.dialer != nil {
		return s.dialer
	}
	return upstream.NewDialer(s.egress, s.executables)
}

func normalizedTestArguments(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return json.RawMessage(`{}`)
	}
	return trimmed
}

func findCertifiedTool(catalog *upstream.Catalog, name string) (routing.MCPTool, bool) {
	if catalog == nil {
		return routing.MCPTool{}, false
	}
	for _, tool := range catalog.Tools {
		if tool.Name == name {
			return tool, true
		}
	}
	return routing.MCPTool{}, false
}

func extractSchemaValidationErrors(err error) []string {
	if err == nil {
		return []string{}
	}
	ve, ok := errors.AsType[*jsonschema.ValidationError](err)
	if !ok {
		return []string{err.Error()}
	}
	out := ve.BasicOutput()
	if out == nil || len(out.Errors) == 0 {
		return []string{ve.Error()}
	}
	messages := make([]string, 0, len(out.Errors))
	seen := map[string]bool{}
	for _, unit := range out.Errors {
		if unit.Error == nil {
			continue
		}
		text := strings.TrimSpace(unit.Error.String())
		if text == "" {
			continue
		}
		loc := unit.InstanceLocation
		var formatted string
		if loc != "" && loc != "/" {
			formatted = loc + ": " + text
		} else {
			formatted = text
		}
		if !seen[formatted] {
			seen[formatted] = true
			messages = append(messages, formatted)
		}
	}
	if len(messages) == 0 {
		return []string{ve.Error()}
	}
	return messages
}

func (s *Server) testTool(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "server_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var in toolTestRequest
	if err := httpkit.DecodeUnique(r, &in); err != nil {
		return httpkit.Reply{}, err
	}
	if err := in.normalizeAndValidate(); err != nil {
		return httpkit.Reply{}, err
	}
	saved, err := Load(r.Context(), s.access.Pool, id, false)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := p.Project(&saved.ProjectID, authz.Change); err != nil {
		return httpkit.Reply{}, err
	}
	response, err := s.executeToolTest(r.Context(), saved, in)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(response, saved.ETag), nil
}

func (s *Server) executeToolTest(ctx context.Context, saved *Definition, in toolTestRequest) (toolTestResponse, error) {
	if saved.RetiredAt != nil {
		return toolTestResponse{}, retired()
	}
	if !saved.Enabled {
		return toolTestResponse{}, problem.Fail(409, "mcp_server_disabled", "Enable this MCP server before testing its tools.")
	}
	tool, ok := findCertifiedTool(saved.Catalog, in.ToolName)
	if !ok {
		return toolTestResponse{}, problem.Fail(404, "mcp_tool_not_found", "The requested tool is not in the server's certified catalog.")
	}

	base := toolTestResponse{
		ServerID:         saved.ID,
		RevisionID:       saved.RevisionID,
		Revision:         saved.Revision,
		ToolName:         tool.Name,
		Mode:             in.Mode,
		ValidationErrors: []string{},
		Content:          []upstream.ToolContent{},
	}

	args := normalizedTestArguments(in.Arguments)
	if err := routing.ValidateToolArguments(tool.InputSchema, args); err != nil {
		base.Valid = false
		base.ValidationErrors = extractSchemaValidationErrors(err)
		base.Executed = false
		base.Status = "invalid_arguments"
		return base, nil
	}
	base.Valid = true

	if in.Mode == toolTestModeValidate {
		base.Executed = false
		base.Status = "valid"
		return base, nil
	}

	if saved.OAuth != nil || saved.Delegation != nil {
		return toolTestResponse{}, problem.Fail(409, "mcp_user_grant_required", "This server uses personal OAuth or delegation grants. Static-credential live tests cannot run; enroll a personal grant to invoke tools.")
	}

	transport := routing.MCPTransport(saved.Transport).OrDefault()
	if transport != routing.MCPStdio {
		if s.egress == nil {
			return toolTestResponse{}, problem.Fail(503, "egress_policy_unavailable", "Live tool tests require provider egress policy.")
		}
		if _, err := s.egress.ValidateEndpoint(saved.Endpoint); err != nil {
			base.Executed = true
			base.Status = "upstream_error"
			base.IsError = true
			base.ErrorCode = "egress_blocked"
			base.ErrorMessage = "The server endpoint is blocked by the configured egress policy."
			return base, nil
		}
	}

	material, err := s.storedCredential(ctx, saved)
	if err != nil {
		return toolTestResponse{}, err
	}
	defer clear(material)

	callCtx, cancel := context.WithTimeout(ctx, toolTestTimeout)
	defer cancel()

	started := time.Now()
	peer, err := s.upstreamDialer()(callCtx, saved.Endpoint, material, upstream.TransportOptions{
		ClientName:  "openllmproxy-tool-tester",
		Timeout:     toolTestTimeout,
		Transport:   transport,
		Stdio:       saved.Stdio.Clone(),
		Executables: s.executables,
	})
	if err != nil {
		base.Executed = true
		base.LatencyMS = time.Since(started).Milliseconds()
		base.Status = "upstream_error"
		base.IsError = true
		if errors.Is(callCtx.Err(), context.DeadlineExceeded) {
			base.ErrorCode = "upstream_timeout"
			base.ErrorMessage = "Timed out connecting to the upstream MCP server after 20 seconds."
		} else {
			base.ErrorCode = "upstream_unavailable"
			base.ErrorMessage = "Could not connect to the upstream MCP server. Verify the endpoint, network reachability, and saved credentials."
		}
		return base, nil
	}
	defer peer.Close(context.WithoutCancel(callCtx))

	result, callErr := peer.CallTool(callCtx, tool.Name, args)
	base.Executed = true
	base.LatencyMS = time.Since(started).Milliseconds()
	if callErr != nil {
		base.Status = "upstream_error"
		base.IsError = true
		if rpcErr, ok := errors.AsType[*upstream.RPCError](callErr); ok {
			if rpcErr.ReflectsCredential(material) {
				base.ErrorCode = "credential_reflected"
				base.ErrorMessage = "The upstream MCP server returned an error that reflected the stored credential and was redacted."
			} else {
				base.ErrorCode = "upstream_rpc_error"
				base.ErrorMessage = fmt.Sprintf("MCP RPC error %d: %s", rpcErr.Code, rpcErr.Message)
			}
			return base, nil
		}
		if errors.Is(callCtx.Err(), context.DeadlineExceeded) {
			base.ErrorCode = "upstream_timeout"
			base.ErrorMessage = "The upstream MCP server did not respond within the 20-second timeout."
			return base, nil
		}
		base.ErrorCode = "upstream_transport_error"
		base.ErrorMessage = "The upstream MCP server failed or returned a response exceeding the 1 MiB limit."
		return base, nil
	}

	if result.ReflectsCredential(material) {
		base.Status = "upstream_error"
		base.IsError = true
		base.ErrorCode = "credential_reflected"
		base.ErrorMessage = "The upstream tool output reflected the stored credential and was redacted."
		return base, nil
	}

	base.IsError = result.IsError
	if result.IsError {
		base.Status = "tool_error"
	} else {
		base.Status = "succeeded"
	}
	if result.Content != nil {
		base.Content = result.Content
	}
	if len(result.StructuredContent) > 0 {
		base.StructuredContent = result.StructuredContent
	}
	return base, nil
}
