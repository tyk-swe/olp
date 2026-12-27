package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/mcp/messages"
	"github.com/tyk-swe/olp/internal/mcp/sessions"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

const (
	rpcParseError     = -32700
	rpcInvalidRequest = -32600
	rpcMethodNotFound = -32601
	rpcInvalidParams  = -32602
	rpcServerError    = -32000
	rpcNotInitialized = -32002
)

type rpcErrorData struct {
	Code              string          `json:"code"`
	Capability        string          `json:"capability,omitempty"`
	Limit             int             `json:"limit,omitempty"`
	RetryAfterSeconds int64           `json:"retry_after_seconds,omitempty"`
	Status            string          `json:"status,omitempty"`
	AttemptID         string          `json:"attempt_id,omitempty"`
	DispatchID        string          `json:"dispatch_id,omitempty"`
	UpstreamData      json.RawMessage `json:"upstream_data,omitempty"`
}

type rpcFailure struct {
	status  int
	code    int
	message string
	data    rpcErrorData
}

func failureRPC(status, code int, failure *apiError) rpcFailure {
	return rpcFailure{status: status, code: code, message: failure.msg, data: rpcErrorData{Code: failure.code}}
}

func writeRPCResult[T any](w http.ResponseWriter, status int, id json.RawMessage, result T) {
	encoded, err := json.Marshal(result)
	if err != nil {
		writeRPCFailure(w, id, rpcFailure{status: http.StatusInternalServerError, code: rpcServerError, message: "The result could not be encoded.", data: rpcErrorData{Code: "encode_failed"}})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(messages.Envelope{JSONRPC: "2.0", ID: messages.IDOrNull(id), Result: encoded})
}

func writeRPCError(w http.ResponseWriter, status int, id json.RawMessage, code int, message string, data rpcErrorData) {
	encoded, _ := json.Marshal(data)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(messages.Envelope{JSONRPC: "2.0", ID: messages.IDOrNull(id), Error: &messages.Error{Code: code, Message: message, Data: encoded}})
}

func writeRPCFailure(w http.ResponseWriter, id json.RawMessage, failure rpcFailure) {
	writeRPCError(w, failure.status, id, failure.code, failure.message, failure.data)
}

func parseRPCMessage(raw []byte) (messages.Message, int, bool) {
	message, code := messages.Parse(raw, oif.Limits{MaxBytes: maxCallBodyBytes, MaxDepth: 64, MaxNodes: 1 << 16})
	if code != 0 {
		return messages.Message{}, code, false
	}
	var selection executionSelection
	if json.Unmarshal(raw, &selection) != nil || selection.supplied() {
		return messages.Message{}, rpcInvalidRequest, false
	}
	return message, 0, true
}

func hasJSONContentType(r *http.Request) bool {
	values := r.Header.Values("Content-Type")
	if len(values) != 1 {
		return false
	}
	media, _, err := mime.ParseMediaType(values[0])
	return err == nil && media == "application/json"
}

func acceptsJSON(r *http.Request) bool {
	sawRange := false
	bestSpec := 0
	bestQ := 0.0
	for _, header := range r.Header.Values("Accept") {
		for _, part := range splitHeaderValues(header) {
			trimmed := strings.TrimSpace(part)
			if trimmed == "" {
				continue
			}
			sawRange = true
			media, params, err := mime.ParseMediaType(trimmed)
			if err != nil {
				continue
			}
			q := 1.0
			if rawQ, ok := params["q"]; ok {
				parsed, valid := parseQualityValue(rawQ)
				if !valid {
					continue
				}
				q = parsed
			}
			spec := jsonMediaRangeSpecificity(media)
			if spec == 0 {
				continue
			}
			if spec > bestSpec || (spec == bestSpec && q > bestQ) {
				bestSpec = spec
				bestQ = q
			}
		}
	}
	if !sawRange {
		return true
	}
	return bestSpec > 0 && bestQ > 0
}

func jsonMediaRangeSpecificity(media string) int {
	switch media {
	case "application/json":
		return 3
	case "application/*":
		return 2
	case "*/*":
		return 1
	default:
		return 0
	}
}

func splitHeaderValues(raw string) []string {
	var parts []string
	start := 0
	inQuotes := false
	escaped := false
	for i := range len(raw) {
		c := raw[i]
		if escaped {
			escaped = false
			continue
		}
		switch c {
		case '\\':
			if inQuotes {
				escaped = true
			}
		case '"':
			inQuotes = !inQuotes
		case ',':
			if !inQuotes {
				parts = append(parts, raw[start:i])
				start = i + 1
			}
		}
	}
	return append(parts, raw[start:])
}

func parseQualityValue(raw string) (float64, bool) {
	if raw == "" {
		return 0, false
	}
	switch raw[0] {
	case '0':
		if len(raw) == 1 {
			return 0, true
		}
		if raw[1] != '.' || len(raw) > 5 {
			return 0, false
		}
		for i := range len(raw) - 2 {
			if c := raw[i+2]; c < '0' || c > '9' {
				return 0, false
			}
		}
		q, err := strconv.ParseFloat(raw, 64)
		return q, err == nil
	case '1':
		if len(raw) == 1 {
			return 1, true
		}
		if raw[1] != '.' || len(raw) > 5 {
			return 0, false
		}
		for i := range len(raw) - 2 {
			if raw[i+2] != '0' {
				return 0, false
			}
		}
		return 1, true
	default:
		return 0, false
	}
}

func (s *Server) requireSession(ctx context.Context, r *http.Request, authority keyauthority.Authority) (sessions.Record, sessions.Binding, *rpcFailure) {
	binding := sessions.BindingOf(authority)
	if s.sessions == nil {
		failure := failureRPC(http.StatusServiceUnavailable, rpcServerError, errSessionUnavailable)
		return sessions.Record{}, binding, &failure
	}
	sessionID := r.Header.Get("Mcp-Session-Id")
	if sessionID == "" {
		failure := failureRPC(http.StatusBadRequest, rpcInvalidRequest, errSessionRequired)
		return sessions.Record{}, binding, &failure
	}
	record, found, err := s.sessions.Access(ctx, sessionID, binding)
	if err != nil {
		failure := failureRPC(http.StatusServiceUnavailable, rpcServerError, errSessionUnavailable)
		return sessions.Record{}, binding, &failure
	}
	if !found {
		failure := failureRPC(http.StatusNotFound, rpcInvalidRequest, errSessionNotFound)
		return sessions.Record{}, binding, &failure
	}
	if protocol := r.Header.Get("MCP-Protocol-Version"); protocol != "" && protocol != record.Protocol {
		failure := failureRPC(http.StatusBadRequest, rpcInvalidRequest, errSessionProtocolMismatch)
		return sessions.Record{}, binding, &failure
	}
	return record, binding, nil
}

func (s *Server) serveStreamableGET(w http.ResponseWriter, r *http.Request) {
	if _, failure := s.reauthenticateSession(r); failure != nil {
		writeRPCFailure(w, nil, failureRPC(failure.status, rpcServerError, failure))
		return
	}
	w.Header().Set("Allow", "POST, DELETE")
	writeRPCFailure(w, nil, rpcFailure{status: http.StatusMethodNotAllowed, code: rpcServerError, message: "This endpoint does not offer a standalone event stream.", data: rpcErrorData{Code: "method_not_allowed"}})
}

func (s *Server) serveStreamableDELETE(w http.ResponseWriter, r *http.Request) {
	authority, failure := s.authenticateSession(r)
	if failure != nil {
		writeRPCFailure(w, nil, failureRPC(failure.status, rpcServerError, failure))
		return
	}
	record, binding, refused := s.requireSession(r.Context(), r, authority)
	if refused != nil {
		writeRPCFailure(w, nil, *refused)
		return
	}
	deleted, err := s.sessions.Delete(r.Context(), record.ID, binding)
	if err != nil {
		writeRPCFailure(w, nil, failureRPC(http.StatusServiceUnavailable, rpcServerError, errSessionUnavailable))
		return
	}
	if !deleted {
		writeRPCFailure(w, nil, failureRPC(http.StatusNotFound, rpcInvalidRequest, errSessionNotFound))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) serveStreamableHTTP(w http.ResponseWriter, r *http.Request) {
	if !hasJSONContentType(r) {
		writeRPCFailure(w, nil, rpcFailure{status: http.StatusUnsupportedMediaType, code: rpcInvalidRequest, message: "Send requests with Content-Type: application/json.", data: rpcErrorData{Code: "unsupported_media_type"}})
		return
	}
	if !acceptsJSON(r) {
		writeRPCFailure(w, nil, rpcFailure{status: http.StatusNotAcceptable, code: rpcInvalidRequest, message: "This endpoint returns application/json; send an Accept header that permits application/json.", data: rpcErrorData{Code: "not_acceptable"}})
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxCallBodyBytes))
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			writeRPCFailure(w, nil, rpcFailure{status: http.StatusRequestEntityTooLarge, code: rpcInvalidRequest, message: "The message exceeds the 1 MiB bound.", data: rpcErrorData{Code: "request_too_large"}})
			return
		}
		writeRPCFailure(w, nil, rpcFailure{status: http.StatusBadRequest, code: rpcParseError, message: "The message could not be read.", data: rpcErrorData{Code: "parse_error"}})
		return
	}
	message, code, ok := parseRPCMessage(raw)
	if !ok {
		dataCode := "invalid_request"
		if code == rpcParseError {
			dataCode = "parse_error"
		}
		writeRPCFailure(w, nil, rpcFailure{status: http.StatusBadRequest, code: code, message: "Supply one JSON-RPC 2.0 message.", data: rpcErrorData{Code: dataCode}})
		return
	}
	authority, failure := s.authenticateSessionMessage(r, message)
	if failure != nil {
		writeRPCFailure(w, message.ID, failureRPC(failure.status, rpcServerError, failure))
		return
	}
	if (message.Kind != messages.Response) && message.Method == "initialize" {
		if len(message.ID) == 0 {
			writeRPCFailure(w, nil, rpcFailure{status: http.StatusBadRequest, code: rpcInvalidRequest, message: "Initialize requires a request ID.", data: rpcErrorData{Code: "invalid_request"}})
			return
		}
		s.initializeSession(w, r, authority, message)
		return
	}
	record, binding, refused := s.requireSession(r.Context(), r, authority)
	if refused != nil {
		writeRPCFailure(w, message.ID, *refused)
		return
	}
	if message.Kind == messages.Response {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if len(message.ID) == 0 {
		if message.Method == "notifications/initialized" {
			initialized, err := s.sessions.Initialize(r.Context(), record.ID, binding)
			if err != nil {
				writeRPCFailure(w, nil, failureRPC(http.StatusServiceUnavailable, rpcServerError, errSessionUnavailable))
				return
			}
			if !initialized {
				writeRPCFailure(w, nil, failureRPC(http.StatusNotFound, rpcInvalidRequest, errSessionNotFound))
				return
			}
		}
		w.WriteHeader(http.StatusAccepted)
		return
	}
	s.serveSessionRequest(w, r, authority, record, message)
}

func (s *Server) authenticateSessionMessage(r *http.Request, message messages.Message) (keyauthority.Authority, *apiError) {
	if (message.Kind != messages.Response) && message.Method == "initialize" {
		return s.authenticate(r)
	}
	return s.authenticateSession(r)
}

func (s *Server) sessionToolset(authority keyauthority.Authority, snapshot *routing.View, requested string) (resolvedToolset, *apiError) {
	if requested != "" {
		return s.resolveToolset(authority, snapshot, requested)
	}
	resolved := []resolvedToolset{}
	for _, toolsetID := range authority.Policy.AllowedToolsets {
		candidate, failure := s.resolveToolset(authority, snapshot, toolsetID)
		if failure == nil {
			resolved = append(resolved, candidate)
		} else if failure.status == http.StatusServiceUnavailable {
			return resolvedToolset{}, failure
		}
	}
	switch len(resolved) {
	case 1:
		return resolved[0], nil
	case 0:
		return resolvedToolset{}, errToolsetNotFound
	default:
		return resolvedToolset{}, fail(http.StatusBadRequest, "toolset_id_required", "invalid_request_error", "This key may use more than one toolset, so select one with the toolset_id query parameter.")
	}
}

type initializeRequest struct {
	ProtocolVersion string `json:"protocolVersion"`
}

type toolsCapability struct {
	ListChanged bool `json:"listChanged"`
}

type initializeCapabilities struct {
	Tools toolsCapability `json:"tools"`
}

type serverInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type initializeResult struct {
	ProtocolVersion string                 `json:"protocolVersion"`
	Capabilities    initializeCapabilities `json:"capabilities"`
	ServerInfo      serverInfo             `json:"serverInfo"`
}

func (s *Server) initializeSession(w http.ResponseWriter, r *http.Request, authority keyauthority.Authority, message messages.Message) {
	var params initializeRequest
	if len(message.Params) == 0 || json.Unmarshal(message.Params, &params) != nil || params.ProtocolVersion == "" {
		writeRPCFailure(w, message.ID, rpcFailure{status: http.StatusBadRequest, code: rpcInvalidParams, message: "Supply initialize parameters with a protocol version.", data: rpcErrorData{Code: "invalid_params"}})
		return
	}
	candidate, refused := s.createSessionRecord(r, authority, messages.NegotiateProtocol(params.ProtocolVersion))
	if refused != nil {
		writeRPCFailure(w, message.ID, *refused)
		return
	}
	w.Header().Set("Mcp-Session-Id", candidate.ID)
	writeInitializeResult(w, message.ID, candidate)
}

func writeInitializeResult(w http.ResponseWriter, id json.RawMessage, record sessions.Record) {
	writeRPCResult(w, http.StatusOK, id, initializeResult{
		ProtocolVersion: record.Protocol,
		Capabilities:    initializeCapabilities{Tools: toolsCapability{ListChanged: false}},
		ServerInfo:      serverInfo{Name: "openllmproxy-tools", Version: "1"},
	})
}

func (s *Server) createSessionRecord(r *http.Request, authority keyauthority.Authority, protocol string) (sessions.Record, *rpcFailure) {
	release, snapshot, failure := s.snapshot()
	if failure != nil {
		refused := failureRPC(failure.status, rpcServerError, failure)
		return sessions.Record{}, &refused
	}
	resolved, failure := s.sessionToolset(authority, snapshot, r.URL.Query().Get("toolset_id"))
	if failure != nil {
		if failure == errToolDefinitionChanged {
			refused := failureRPC(http.StatusOK, rpcServerError, failure)
			return sessions.Record{}, &refused
		}
		refused := failureRPC(failure.status, rpcInvalidParams, failure)
		return sessions.Record{}, &refused
	}
	if s.sessions == nil {
		refused := failureRPC(http.StatusServiceUnavailable, rpcServerError, errSessionCreateUnavailable)
		return sessions.Record{}, &refused
	}
	certifications := s.certifyToolsetServers(r.Context(), authority, resolved)
	for _, state := range certifications {
		if state == sessions.Invalid {
			refused := failureRPC(errCatalogUnavailable.status, rpcServerError, errCatalogUnavailable)
			return sessions.Record{}, &refused
		}
	}
	sessionID, err := sessions.NewID()
	if err != nil {
		refused := failureRPC(http.StatusServiceUnavailable, rpcServerError, errSessionCreateUnavailable)
		return sessions.Record{}, &refused
	}
	candidate := sessions.Record{
		ID: sessionID, Binding: sessions.BindingOf(authority), Protocol: protocol,
		ToolsetID: resolved.id, ToolsetRevisionID: resolved.revisionID,
		ReleaseID: releaseIDFor(release, snapshot), Certifications: certifications,
	}
	created, err := s.sessions.Create(r.Context(), candidate)
	if err != nil {
		refused := failureRPC(http.StatusServiceUnavailable, rpcServerError, errSessionCreateUnavailable)
		return sessions.Record{}, &refused
	}
	if !created {
		refused := rpcFailure{status: http.StatusTooManyRequests, code: rpcServerError, message: errSessionLimit.msg, data: rpcErrorData{Code: errSessionLimit.code, Limit: sessions.MaxPerKey}}
		return sessions.Record{}, &refused
	}
	return candidate, nil
}

func unsupportedCapability(method string) (string, bool) {
	for _, prefix := range []struct {
		prefix     string
		capability string
	}{
		{"sampling/", "sampling"},
		{"elicitation/", "elicitation"},
		{"roots/", "roots"},
		{"resources/", "resources"},
		{"prompts/", "prompts"},
		{"completion/", "completion"},
		{"logging/", "logging"},
		{"tasks/", "tasks"},
	} {
		if strings.HasPrefix(method, prefix.prefix) {
			return prefix.capability, true
		}
	}
	return "", false
}

type pingResult struct{}

func (s *Server) serveSessionRequest(w http.ResponseWriter, r *http.Request, authority keyauthority.Authority, current sessions.Record, message messages.Message) {
	if !current.Initialized && message.Method != "ping" {
		writeRPCFailure(w, message.ID, failureRPC(http.StatusOK, rpcNotInitialized, errSessionNotInitialized))
		return
	}
	switch message.Method {
	case "ping":
		resolved, _, _, failure := s.pinnedToolsetSummary(current)
		if failure != nil {
			s.writeSessionFailure(w, r, current, message.ID, failure)
			return
		}
		if failure = s.reauthorizeSession(authority, current, resolved); failure != nil {
			s.writeSessionFailure(w, r, current, message.ID, failure)
			return
		}
		writeRPCResult(w, http.StatusOK, message.ID, pingResult{})
	case "tools/list":
		s.sessionListTools(w, r, authority, current, message)
	case "tools/call":
		s.sessionCallTool(w, r, authority, current, message)
	default:
		if capability, ok := unsupportedCapability(message.Method); ok {
			writeRPCFailure(w, message.ID, rpcFailure{status: http.StatusOK, code: rpcMethodNotFound, message: "The " + capability + " capability is not supported at this endpoint.", data: rpcErrorData{Code: "unsupported_capability", Capability: capability}})
			return
		}
		writeRPCFailure(w, message.ID, rpcFailure{status: http.StatusOK, code: rpcMethodNotFound, message: "Method not found.", data: rpcErrorData{Code: "method_not_found"}})
	}
}

func (s *Server) reauthorizeSession(authority keyauthority.Authority, current sessions.Record, resolved resolvedToolsetSummary) *apiError {
	if err := s.runtime.AuthorizeAgentResource(authority, "tools", current.ToolsetID, current.ToolsetRevisionID, *authority.ProjectID); err != nil {
		if errors.Is(err, release.ErrStaleAuthority) {
			return fail(http.StatusServiceUnavailable, "authority_unavailable", "api_error", "Key authority is unavailable; retry shortly.")
		}
		if s.driftScoped(authority, resolved) {
			if resolved.summary.ToolCount == 0 {
				return errToolDefinitionChanged
			}
			return nil
		}
		return errToolsetNotFound
	}
	return nil
}

func (s *Server) writeSessionFailure(w http.ResponseWriter, r *http.Request, current sessions.Record, id json.RawMessage, failure *apiError) {
	if failure == errToolsetNotFound {
		s.endSession(r.Context(), current)
	}
	writeRPCFailure(w, id, failureRPC(http.StatusOK, rpcServerError, failure))
}

func (s *Server) pinnedToolsetSummary(current sessions.Record) (resolvedToolsetSummary, *release.Release, *routing.View, *apiError) {
	release, snapshot, failure := s.snapshot()
	if failure != nil {
		return resolvedToolsetSummary{}, nil, nil, failure
	}
	if !snapshot.HasAgentPublicationRevision(current.Binding.ProjectID(), "toolset", current.ToolsetID, current.ToolsetRevisionID) {
		return resolvedToolsetSummary{}, nil, nil, errToolsetNotFound
	}
	summary, ok := snapshot.MCPToolsetSummary(current.ToolsetRevisionID)
	if !ok {
		return resolvedToolsetSummary{}, nil, nil, errToolsetNotFound
	}
	return resolvedToolsetSummary{id: current.ToolsetID, revisionID: current.ToolsetRevisionID, summary: summary}, release, snapshot, nil
}

func (s *Server) pinnedToolset(current sessions.Record) (resolvedToolset, *release.Release, *routing.View, *apiError) {
	release, snapshot, failure := s.snapshot()
	if failure != nil {
		return resolvedToolset{}, nil, nil, failure
	}
	if !snapshot.HasAgentPublicationRevision(current.Binding.ProjectID(), "toolset", current.ToolsetID, current.ToolsetRevisionID) {
		return resolvedToolset{}, nil, nil, errToolsetNotFound
	}
	resolution, ok := snapshot.MCPToolset(current.ToolsetRevisionID)
	if !ok {
		return resolvedToolset{}, nil, nil, errToolsetNotFound
	}
	return toolsetFromResolution(current.ToolsetID, current.ToolsetRevisionID, resolution), release, snapshot, nil
}
