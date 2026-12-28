package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/mcp/messages"
	"github.com/tyk-swe/olp/internal/mcp/sessions"
	"github.com/tyk-swe/olp/internal/mcp/upstream"
	"github.com/tyk-swe/olp/internal/routing"
)

func serverPrefix(serverID string) string {
	return strings.ReplaceAll(serverID, "-", "")
}

func federatedIdentifier(serverID, name string) string {
	return serverPrefix(serverID) + "-" + name
}

func parseFederatedIdentifier(value string) (prefix, name string, ok bool) {
	prefix, name, ok = strings.Cut(value, "-")
	if !ok || prefix == "" || name == "" {
		return "", "", false
	}
	return prefix, name, true
}

func federatedResourceURI(serverID, uri string) string {
	return "olp://" + serverPrefix(serverID) + "/" + uri
}

func parseFederatedResourceURI(value string) (prefix, uri string, ok bool) {
	rest, ok := strings.CutPrefix(value, "olp://")
	if !ok {
		return "", "", false
	}
	prefix, uri, ok = strings.Cut(rest, "/")
	if !ok || prefix == "" || uri == "" {
		return "", "", false
	}
	return prefix, uri, true
}

func needsResourceNamespacing(current sessions.Record) bool {
	if current.IsFederated() {
		return true
	}
	resourceServers := 0
	for _, caps := range current.Capabilities {
		if caps.Resources {
			resourceServers++
			if resourceServers > 1 {
				return true
			}
		}
	}
	return false
}

// Only advertise olp:// links for servers that can handle resources/read.
func namespaceServerResources(current sessions.Record, serverID string) bool {
	return current.ServerCapabilities(serverID).Resources && needsResourceNamespacing(current)
}

func rewriteToolContentResourceURIs(content *upstream.ToolContent, serverID string) {
	if content.Resource != nil && content.Resource.URI != "" {
		content.Resource.URI = federatedResourceURI(serverID, content.Resource.URI)
	}
	if content.Type == "resource_link" && content.URI != "" {
		content.URI = federatedResourceURI(serverID, content.URI)
	}
}

func namespaceToolContentResources(content []upstream.ToolContent, serverID string, namespace bool) []upstream.ToolContent {
	if content == nil {
		return []upstream.ToolContent{}
	}
	if !namespace {
		return content
	}
	rewritten := cloneToolContent(content)
	for i := range rewritten {
		rewriteToolContentResourceURIs(&rewritten[i], serverID)
	}
	return rewritten
}

type wireTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

type listToolsResult struct {
	Tools []wireTool `json:"tools"`
}

func (s *Server) endSession(ctx context.Context, current sessions.Record) {
	if s.sessions == nil {
		return
	}
	_, _ = s.sessions.Delete(ctx, current.ID, current.Binding)
}

func (s *Server) sessionListTools(w http.ResponseWriter, r *http.Request, authority keyauthority.Authority, current sessions.Record, message messages.Message) {
	var params struct {
		Cursor string `json:"cursor"`
	}
	if len(message.Params) > 0 && string(message.Params) != "null" && json.Unmarshal(message.Params, &params) != nil {
		writeRPCFailure(w, message.ID, rpcFailure{status: http.StatusOK, code: rpcInvalidParams, message: "Supply valid tools/list parameters.", data: rpcErrorData{Code: "invalid_params"}})
		return
	}
	if params.Cursor != "" {
		writeRPCFailure(w, message.ID, rpcFailure{status: http.StatusOK, code: rpcInvalidParams, message: "The cursor was not issued by this endpoint.", data: rpcErrorData{Code: "invalid_cursor"}})
		return
	}
	resolvedToolsets, _, _, failure := s.pinnedToolsets(current)
	if failure != nil {
		s.writeSessionFailure(w, r, current, message.ID, failure)
		return
	}
	summaries := make([]resolvedToolsetSummary, 0, len(resolvedToolsets))
	for _, ts := range resolvedToolsets {
		summaries = append(summaries, ts.summary())
	}
	if failure = s.reauthorizeSessionToolsets(authority, summaries); failure != nil {
		s.writeSessionFailure(w, r, current, message.ID, failure)
		return
	}
	for _, ts := range resolvedToolsets {
		if failure = ts.listingFailure(); failure != nil {
			writeRPCFailure(w, message.ID, failureRPC(http.StatusOK, rpcServerError, failure))
			return
		}
	}
	federated := current.IsFederated()
	tools := []wireTool{}
	seen := map[string]struct{}{}
	for _, ts := range resolvedToolsets {
		for _, tool := range ts.tools {
			name := tool.Alias
			if federated {
				name = federatedIdentifier(tool.ServerID, tool.Alias)
				if _, dup := seen[name]; dup {
					continue
				}
				seen[name] = struct{}{}
			}
			tools = append(tools, wireTool{Name: name, Description: tool.Description, InputSchema: tool.InputSchema})
		}
	}
	writeRPCResult(w, http.StatusOK, message.ID, listToolsResult{Tools: tools})
}

type sessionCallRequest struct {
	executionSelection
	Name      string           `json:"name"`
	Arguments json.RawMessage  `json:"arguments"`
	Meta      *callRequestMeta `json:"_meta"`
}

type callRequestMeta struct {
	CallID *string `json:"olp.call_id"`
}

func (r sessionCallRequest) callID() *string {
	if r.Meta == nil {
		return nil
	}
	return r.Meta.CallID
}

func (s *Server) lookupSessionTool(current sessions.Record, summaries []resolvedToolsetSummary, snapshot *routing.View, requestedName string) (resolvedToolsetSummary, routing.MCPToolsetTool, toolLookup, bool) {
	if !current.IsFederated() {
		resolved := summaries[0]
		tool, status, ok := snapshot.MCPToolsetLookup(resolved.revisionID, requestedName)
		if !ok {
			return resolved, routing.MCPToolsetTool{}, toolMissing, false
		}
		return resolved, tool, lookupStatus(status), true
	}
	prefix, alias, valid := parseFederatedIdentifier(requestedName)
	if !valid {
		return resolvedToolsetSummary{}, routing.MCPToolsetTool{}, toolMissing, true
	}
	for _, resolved := range summaries {
		tool, status, ok := snapshot.MCPToolsetLookup(resolved.revisionID, alias)
		if !ok {
			return resolved, routing.MCPToolsetTool{}, toolMissing, false
		}
		found := lookupStatus(status)
		switch found {
		case toolFound:
			if serverPrefix(tool.ServerID) == prefix {
				return resolved, tool, toolFound, true
			}
		case toolDrifted, toolInvalidSchema, toolServerMissing:
			resolution, hasRes := snapshot.MCPToolset(resolved.revisionID)
			if hasRes && driftedMatchesPrefix(resolution, found, alias, prefix) {
				return resolved, routing.MCPToolsetTool{}, found, true
			}
		}
	}
	return resolvedToolsetSummary{}, routing.MCPToolsetTool{}, toolMissing, true
}

func driftedMatchesPrefix(resolution routing.MCPToolsetResolution, kind toolLookup, alias, prefix string) bool {
	var list []routing.MCPDriftedTool
	switch kind {
	case toolDrifted:
		list = resolution.Drifted
	case toolInvalidSchema:
		list = resolution.Invalid
	case toolServerMissing:
		list = resolution.Missing
	}
	for _, pin := range list {
		if pin.Alias == alias && serverPrefix(pin.ServerID) == prefix {
			return true
		}
	}
	return false
}

func (s *Server) sessionCallTool(w http.ResponseWriter, r *http.Request, authority keyauthority.Authority, current sessions.Record, message messages.Message) {
	var params sessionCallRequest
	if len(message.Params) == 0 || json.Unmarshal(message.Params, &params) != nil || params.Name == "" {
		writeRPCFailure(w, message.ID, rpcFailure{status: http.StatusOK, code: rpcInvalidParams, message: "Supply the tool name to call.", data: rpcErrorData{Code: "invalid_params"}})
		return
	}
	if params.executionSelection.supplied() {
		writeRPCFailure(w, message.ID, rpcFailure{status: http.StatusOK, code: rpcInvalidParams, message: "The registered server determines transport and executable settings.", data: rpcErrorData{Code: "invalid_params"}})
		return
	}
	if failure := callIDFailure(params.callID()); failure != nil {
		writeRPCFailure(w, message.ID, rpcFailure{status: http.StatusOK, code: rpcInvalidParams, message: failure.msg, data: rpcErrorData{Code: failure.code}})
		return
	}
	summaries, rel, snapshot, failure := s.pinnedToolsetSummaries(current)
	if failure != nil {
		s.writeSessionFailure(w, r, current, message.ID, failure)
		return
	}
	if failure = s.reauthorizeSessionToolsets(authority, summaries); failure != nil {
		s.writeSessionFailure(w, r, current, message.ID, failure)
		return
	}
	resolved, tool, found, ok := s.lookupSessionTool(current, summaries, snapshot, params.Name)
	if !ok || found == toolServerMissing {
		s.writeSessionFailure(w, r, current, message.ID, errToolsetNotFound)
		return
	}
	if failure := toolLookupFailure(found); failure != nil {
		code := rpcInvalidParams
		if found == toolDrifted || found == toolInvalidSchema {
			code = rpcServerError
		}
		writeRPCFailure(w, message.ID, failureRPC(http.StatusOK, code, failure))
		return
	}
	certification := current.Certification(tool.ServerID)
	if certification == sessions.Drifted {
		writeRPCFailure(w, message.ID, failureRPC(http.StatusOK, rpcServerError, errToolDefinitionChanged))
		return
	}
	arguments := normalizedArguments(params.Arguments)
	if err := tool.ValidateArguments(arguments); err != nil {
		writeRPCFailure(w, message.ID, rpcFailure{status: http.StatusOK, code: rpcInvalidParams, message: "The arguments do not match the pinned tool schema.", data: rpcErrorData{Code: "invalid_tool_arguments"}})
		return
	}
	if !s.executor.available() {
		writeRPCFailure(w, message.ID, failureRPC(http.StatusOK, rpcServerError, errLedger))
		return
	}
	outcome := s.executor.Execute(r.Context(), CallRequest{Authority: authority, ToolsetID: resolved.id, ToolsetRevisionID: resolved.revisionID, Tool: tool, Arguments: arguments, ReleaseID: current.ReleaseID, CallID: *params.callID(), Release: rel, Policies: snapshot})
	if refused, ok := outcome.Outcome.(Refused); ok && refused.Failure.Code == "permission_denied" && s.driftScoped(authority, resolved) {
		writeRPCFailure(w, message.ID, failureRPC(http.StatusOK, rpcServerError, errToolDefinitionChanged))
		return
	}
	s.recordCallCertification(r.Context(), current, tool, certification, outcome)
	writeSessionExecution(w, message.ID, resolvedToolset{id: resolved.id, revisionID: resolved.revisionID}, tool.ServerID, namespaceServerResources(current, tool.ServerID), outcome)
}

func (s *Server) recordCallCertification(ctx context.Context, current sessions.Record, tool routing.MCPToolsetTool, before sessions.Certification, execution Execution) {
	if s.sessions == nil {
		return
	}
	if refused, ok := execution.Outcome.(Refused); ok {
		if execution.Certification == sessions.Drifted {
			_, _ = s.sessions.Certify(ctx, current.ID, current.Binding, tool.ServerID, sessions.Drifted)
		} else if refused.Failure.Code == "permission_denied" {
			s.endSession(ctx, current)
		}
		return
	}
	if execution.ListChanged {
		_, _ = s.sessions.Certify(ctx, current.ID, current.Binding, tool.ServerID, sessions.Invalid)
		return
	}
	if before == sessions.Invalid && execution.Certification == sessions.Certified {
		_, _ = s.sessions.Certify(ctx, current.ID, current.Binding, tool.ServerID, sessions.Certified)
	}
}
