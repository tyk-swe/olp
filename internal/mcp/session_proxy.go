package mcp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/mcp/messages"
	"github.com/tyk-swe/olp/internal/mcp/sessions"
	"github.com/tyk-swe/olp/internal/mcp/upstream"
	"github.com/tyk-swe/olp/internal/routing"
)

const (
	proxyListTimeout       = 10 * time.Second
	maxConcurrentProxyList = 4
	maxProxyListPages      = 16
	maxProxyItemsPerServer = 512
)

type pinnedServerTarget struct {
	toolsetID         string
	toolsetRevisionID string
	tool              routing.MCPToolsetTool
}

func pinnedServersForCapability(toolsets []resolvedToolset, current sessions.Record, wantResources, wantPrompts bool) []pinnedServerTarget {
	byServer := map[string]pinnedServerTarget{}
	for _, ts := range toolsets {
		for _, tool := range ts.tools {
			if _, ok := byServer[tool.ServerID]; ok {
				continue
			}
			caps := current.ServerCapabilities(tool.ServerID)
			if (wantResources && !caps.Resources) || (wantPrompts && !caps.Prompts) {
				continue
			}
			byServer[tool.ServerID] = pinnedServerTarget{
				toolsetID:         ts.id,
				toolsetRevisionID: ts.revisionID,
				tool:              tool,
			}
		}
	}
	targets := make([]pinnedServerTarget, 0, len(byServer))
	for _, target := range byServer {
		targets = append(targets, target)
	}
	slices.SortFunc(targets, func(a, b pinnedServerTarget) int {
		return cmp.Compare(a.tool.ServerID, b.tool.ServerID)
	})
	return targets
}

func (s *Server) authorizeProxySession(w http.ResponseWriter, r *http.Request, authority keyauthority.Authority, current sessions.Record, id json.RawMessage) ([]resolvedToolset, bool) {
	resolvedToolsets, _, _, failure := s.pinnedToolsets(current)
	if failure != nil {
		s.writeSessionFailure(w, r, current, id, failure)
		return nil, false
	}
	summaries := make([]resolvedToolsetSummary, 0, len(resolvedToolsets))
	for _, ts := range resolvedToolsets {
		summaries = append(summaries, ts.summary())
	}
	if failure = s.reauthorizeSessionToolsets(authority, summaries); failure != nil {
		s.writeSessionFailure(w, r, current, id, failure)
		return nil, false
	}
	return resolvedToolsets, true
}

func parseListCursorParams(raw json.RawMessage, method string) *rpcFailure {
	var params struct {
		Cursor string `json:"cursor"`
	}
	if len(raw) > 0 && string(raw) != "null" && json.Unmarshal(raw, &params) != nil {
		return &rpcFailure{status: http.StatusOK, code: rpcInvalidParams, message: "Supply valid " + method + " parameters.", data: rpcErrorData{Code: "invalid_params"}}
	}
	if params.Cursor != "" {
		return &rpcFailure{status: http.StatusOK, code: rpcInvalidParams, message: "The cursor was not issued by this endpoint.", data: rpcErrorData{Code: "invalid_cursor"}}
	}
	return nil
}

func writeBoundedRPCResult[T any](w http.ResponseWriter, id json.RawMessage, result T) {
	encoded, err := json.Marshal(result)
	if err != nil {
		writeRPCFailure(w, id, rpcFailure{status: http.StatusOK, code: rpcServerError, message: "The result could not be encoded.", data: rpcErrorData{Code: "encode_failed"}})
		return
	}
	if len(encoded) > maxCallBodyBytes {
		writeRPCFailure(w, id, rpcFailure{status: http.StatusOK, code: rpcServerError, message: "The upstream response exceeds the 1 MiB bound.", data: rpcErrorData{Code: "upstream_unavailable"}})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(messages.Envelope{JSONRPC: "2.0", ID: messages.IDOrNull(id), Result: encoded})
}

func (s *Server) proxyRPCFailure(failure *Failure, retryAfter time.Duration) rpcFailure {
	apiErr := apiFailure(failure)
	return rpcFailure{
		status:  http.StatusOK,
		code:    rpcServerError,
		message: apiErr.msg,
		data: rpcErrorData{
			Code:              apiErr.code,
			RetryAfterSeconds: int64((retryAfter + time.Second - 1) / time.Second),
		},
	}
}

func (s *Server) withUpstreamProxy(
	ctx context.Context,
	authority keyauthority.Authority,
	target pinnedServerTarget,
	timeout time.Duration,
	fn func(ctx context.Context, peer upstream.Upstream, credential []byte) error,
) *rpcFailure {
	if s.executor == nil || s.executor.connect == nil || s.executor.authority == nil {
		f := failureRPC(http.StatusOK, rpcServerError, fail(http.StatusBadGateway, "upstream_unavailable", "api_error", "Upstream MCP proxying is unavailable."))
		return &f
	}
	callReq := CallRequest{
		Authority:         authority,
		ToolsetID:         target.toolsetID,
		ToolsetRevisionID: target.toolsetRevisionID,
		Tool:              target.tool,
	}
	if authFailure := s.executor.currentToolAuthority(callReq); authFailure != nil {
		f := s.proxyRPCFailure(authFailure, 0)
		return &f
	}
	leases, rateFailure, retryAfter := s.executor.reserveToolRate(ctx, callReq)
	if rateFailure != nil {
		f := s.proxyRPCFailure(rateFailure, retryAfter)
		return &f
	}
	dispatched := false
	defer func() {
		s.executor.finishLeases(context.WithoutCancel(ctx), leases, dispatched)
	}()

	credential, credFailure := s.executor.loadCredential(ctx, authority, target.tool)
	if credFailure != nil {
		f := s.proxyRPCFailure(credFailure, 0)
		return &f
	}
	if credential != nil {
		defer clear(credential)
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	peer, err := s.executor.connect(callCtx, target.tool.Endpoint, credential, upstream.TransportOptions{
		ClientName: "openllmproxy-tools",
		Timeout:    timeout,
		Transport:  target.tool.Transport,
		Stdio:      target.tool.Stdio,
	})
	if err != nil {
		f := failureRPC(http.StatusOK, rpcServerError, fail(http.StatusBadGateway, "upstream_unavailable", "api_error", "The upstream MCP server could not be reached."))
		return &f
	}
	defer peer.Close(context.WithoutCancel(ctx))

	dispatched = true
	if err := fn(callCtx, peer, credential); err != nil {
		if rpcErr, ok := errors.AsType[*upstream.RPCError](err); ok {
			if rpcErr.ReflectsCredential(credential) {
				rpcErr = &upstream.RPCError{Code: rpcErr.Code, Message: "The upstream MCP server returned an error."}
			}
			msg := rpcErr.Message
			if msg == "" {
				msg = "The upstream MCP server returned an error."
			}
			return &rpcFailure{
				status:  http.StatusOK,
				code:    rpcErr.Code,
				message: msg,
				data:    rpcErrorData{Code: "upstream_error", UpstreamData: rpcErr.Data},
			}
		}
		f := failureRPC(http.StatusOK, rpcServerError, fail(http.StatusBadGateway, "upstream_unavailable", "api_error", "The upstream MCP server returned an invalid or blocked response."))
		return &f
	}
	return nil
}

func fanOutProxyList[T any](
	ctx context.Context,
	targets []pinnedServerTarget,
	fetch func(ctx context.Context, target pinnedServerTarget) ([]T, *rpcFailure),
) ([]T, *rpcFailure) {
	if len(targets) == 0 {
		return []T{}, nil
	}
	results := make([][]T, len(targets))
	failures := make([]*rpcFailure, len(targets))
	slots := make(chan struct{}, maxConcurrentProxyList)
	var pending sync.WaitGroup
	for index, target := range targets {
		pending.Go(func() {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-ctx.Done():
				f := failureRPC(http.StatusOK, rpcServerError, fail(http.StatusBadGateway, "upstream_unavailable", "api_error", "The upstream MCP server timed out."))
				failures[index] = &f
				return
			}
			results[index], failures[index] = fetch(ctx, target)
		})
	}
	pending.Wait()
	for _, f := range failures {
		if f != nil {
			return nil, f
		}
	}
	combined := []T{}
	for _, items := range results {
		combined = append(combined, items...)
	}
	return combined, nil
}

func (s *Server) sessionListResources(w http.ResponseWriter, r *http.Request, authority keyauthority.Authority, current sessions.Record, message messages.Message) {
	if invalid := parseListCursorParams(message.Params, "resources/list"); invalid != nil {
		writeRPCFailure(w, message.ID, *invalid)
		return
	}
	toolsets, ok := s.authorizeProxySession(w, r, authority, current, message.ID)
	if !ok {
		return
	}
	targets := pinnedServersForCapability(toolsets, current, true, false)
	namespace := current.IsFederated() || len(targets) > 1
	resources, failure := fanOutProxyList(r.Context(), targets, func(ctx context.Context, target pinnedServerTarget) ([]upstream.Resource, *rpcFailure) {
		var collected []upstream.Resource
		refused := s.withUpstreamProxy(ctx, authority, target, proxyListTimeout, func(callCtx context.Context, peer upstream.Upstream, credential []byte) error {
			cursors := map[string]bool{}
			cursor := ""
			for range maxProxyListPages {
				page, err := peer.ListResources(callCtx, cursor)
				if err != nil {
					return err
				}
				if upstream.ReflectsCredential(page, credential) {
					return upstream.ErrTransport
				}
				for _, res := range page.Resources {
					if len(collected) >= maxProxyItemsPerServer {
						return upstream.ErrTransport
					}
					if namespace {
						res.URI = federatedResourceURI(target.tool.ServerID, res.URI)
					}
					collected = append(collected, res)
				}
				if page.NextCursor == "" {
					return nil
				}
				if len(page.NextCursor) > 1024 || cursors[page.NextCursor] {
					return upstream.ErrTransport
				}
				cursors[page.NextCursor] = true
				cursor = page.NextCursor
			}
			return upstream.ErrTransport
		})
		return collected, refused
	})
	if failure != nil {
		writeRPCFailure(w, message.ID, *failure)
		return
	}
	writeBoundedRPCResult(w, message.ID, upstream.ResourceList{Resources: resources})
}

func (s *Server) sessionListResourceTemplates(w http.ResponseWriter, r *http.Request, authority keyauthority.Authority, current sessions.Record, message messages.Message) {
	if invalid := parseListCursorParams(message.Params, "resources/templates/list"); invalid != nil {
		writeRPCFailure(w, message.ID, *invalid)
		return
	}
	toolsets, ok := s.authorizeProxySession(w, r, authority, current, message.ID)
	if !ok {
		return
	}
	targets := pinnedServersForCapability(toolsets, current, true, false)
	namespace := current.IsFederated() || len(targets) > 1
	templates, failure := fanOutProxyList(r.Context(), targets, func(ctx context.Context, target pinnedServerTarget) ([]upstream.ResourceTemplate, *rpcFailure) {
		var collected []upstream.ResourceTemplate
		refused := s.withUpstreamProxy(ctx, authority, target, proxyListTimeout, func(callCtx context.Context, peer upstream.Upstream, credential []byte) error {
			cursors := map[string]bool{}
			cursor := ""
			for range maxProxyListPages {
				page, err := peer.ListResourceTemplates(callCtx, cursor)
				if err != nil {
					return err
				}
				if upstream.ReflectsCredential(page, credential) {
					return upstream.ErrTransport
				}
				for _, tmpl := range page.ResourceTemplates {
					if len(collected) >= maxProxyItemsPerServer {
						return upstream.ErrTransport
					}
					if namespace {
						tmpl.URITemplate = federatedResourceURI(target.tool.ServerID, tmpl.URITemplate)
					}
					collected = append(collected, tmpl)
				}
				if page.NextCursor == "" {
					return nil
				}
				if len(page.NextCursor) > 1024 || cursors[page.NextCursor] {
					return upstream.ErrTransport
				}
				cursors[page.NextCursor] = true
				cursor = page.NextCursor
			}
			return upstream.ErrTransport
		})
		return collected, refused
	})
	if failure != nil {
		writeRPCFailure(w, message.ID, *failure)
		return
	}
	writeBoundedRPCResult(w, message.ID, upstream.ResourceTemplateList{ResourceTemplates: templates})
}

func (s *Server) sessionReadResource(w http.ResponseWriter, r *http.Request, authority keyauthority.Authority, current sessions.Record, message messages.Message) {
	var params struct {
		URI string `json:"uri"`
	}
	if len(message.Params) == 0 || json.Unmarshal(message.Params, &params) != nil || params.URI == "" {
		writeRPCFailure(w, message.ID, rpcFailure{status: http.StatusOK, code: rpcInvalidParams, message: "Supply the resource URI to read.", data: rpcErrorData{Code: "invalid_params"}})
		return
	}
	toolsets, ok := s.authorizeProxySession(w, r, authority, current, message.ID)
	if !ok {
		return
	}
	targets := pinnedServersForCapability(toolsets, current, true, false)
	namespace := current.IsFederated() || len(targets) > 1
	target, upstreamURI, found := resolveResourceTarget(targets, namespace, params.URI)
	if !found {
		writeRPCFailure(w, message.ID, rpcFailure{status: http.StatusOK, code: rpcInvalidParams, message: "The resource does not belong to a pinned server with resources support.", data: rpcErrorData{Code: "resource_not_found"}})
		return
	}
	var result upstream.ReadResourceResult
	refused := s.withUpstreamProxy(r.Context(), authority, target, defaultCallTimeout, func(callCtx context.Context, peer upstream.Upstream, credential []byte) error {
		readResult, err := peer.ReadResource(callCtx, upstreamURI)
		if err != nil {
			return err
		}
		if readResult.ReflectsCredential(credential) {
			return upstream.ErrTransport
		}
		if namespace {
			for i := range readResult.Contents {
				readResult.Contents[i].URI = federatedResourceURI(target.tool.ServerID, readResult.Contents[i].URI)
			}
		}
		result = readResult
		return nil
	})
	if refused != nil {
		writeRPCFailure(w, message.ID, *refused)
		return
	}
	writeBoundedRPCResult(w, message.ID, result)
}

func resolveResourceTarget(targets []pinnedServerTarget, namespace bool, requestedURI string) (pinnedServerTarget, string, bool) {
	if len(targets) == 0 {
		return pinnedServerTarget{}, "", false
	}
	if !namespace {
		return targets[0], requestedURI, true
	}
	prefix, originalURI, ok := parseFederatedResourceURI(requestedURI)
	if !ok {
		return pinnedServerTarget{}, "", false
	}
	for _, target := range targets {
		if serverPrefix(target.tool.ServerID) == prefix {
			return target, originalURI, true
		}
	}
	return pinnedServerTarget{}, "", false
}

func (s *Server) sessionListPrompts(w http.ResponseWriter, r *http.Request, authority keyauthority.Authority, current sessions.Record, message messages.Message) {
	if invalid := parseListCursorParams(message.Params, "prompts/list"); invalid != nil {
		writeRPCFailure(w, message.ID, *invalid)
		return
	}
	toolsets, ok := s.authorizeProxySession(w, r, authority, current, message.ID)
	if !ok {
		return
	}
	targets := pinnedServersForCapability(toolsets, current, false, true)
	namespace := current.IsFederated() || len(targets) > 1
	prompts, failure := fanOutProxyList(r.Context(), targets, func(ctx context.Context, target pinnedServerTarget) ([]upstream.Prompt, *rpcFailure) {
		var collected []upstream.Prompt
		refused := s.withUpstreamProxy(ctx, authority, target, proxyListTimeout, func(callCtx context.Context, peer upstream.Upstream, credential []byte) error {
			cursors := map[string]bool{}
			cursor := ""
			for range maxProxyListPages {
				page, err := peer.ListPrompts(callCtx, cursor)
				if err != nil {
					return err
				}
				if upstream.ReflectsCredential(page, credential) {
					return upstream.ErrTransport
				}
				for _, prompt := range page.Prompts {
					if len(collected) >= maxProxyItemsPerServer {
						return upstream.ErrTransport
					}
					if namespace {
						prompt.Name = federatedIdentifier(target.tool.ServerID, prompt.Name)
					}
					collected = append(collected, prompt)
				}
				if page.NextCursor == "" {
					return nil
				}
				if len(page.NextCursor) > 1024 || cursors[page.NextCursor] {
					return upstream.ErrTransport
				}
				cursors[page.NextCursor] = true
				cursor = page.NextCursor
			}
			return upstream.ErrTransport
		})
		return collected, refused
	})
	if failure != nil {
		writeRPCFailure(w, message.ID, *failure)
		return
	}
	writeBoundedRPCResult(w, message.ID, upstream.PromptList{Prompts: prompts})
}

func (s *Server) sessionGetPrompt(w http.ResponseWriter, r *http.Request, authority keyauthority.Authority, current sessions.Record, message messages.Message) {
	var params struct {
		Name      string            `json:"name"`
		Arguments map[string]string `json:"arguments"`
	}
	if len(message.Params) == 0 || json.Unmarshal(message.Params, &params) != nil || params.Name == "" {
		writeRPCFailure(w, message.ID, rpcFailure{status: http.StatusOK, code: rpcInvalidParams, message: "Supply the prompt name to get.", data: rpcErrorData{Code: "invalid_params"}})
		return
	}
	toolsets, ok := s.authorizeProxySession(w, r, authority, current, message.ID)
	if !ok {
		return
	}
	targets := pinnedServersForCapability(toolsets, current, false, true)
	namespace := current.IsFederated() || len(targets) > 1
	target, upstreamName, found := resolvePromptTarget(targets, namespace, params.Name)
	if !found {
		writeRPCFailure(w, message.ID, rpcFailure{status: http.StatusOK, code: rpcInvalidParams, message: "The prompt does not belong to a pinned server with prompts support.", data: rpcErrorData{Code: "prompt_not_found"}})
		return
	}
	var result upstream.GetPromptResult
	refused := s.withUpstreamProxy(r.Context(), authority, target, defaultCallTimeout, func(callCtx context.Context, peer upstream.Upstream, credential []byte) error {
		promptResult, err := peer.GetPrompt(callCtx, upstreamName, params.Arguments)
		if err != nil {
			return err
		}
		if promptResult.ReflectsCredential(credential) {
			return upstream.ErrTransport
		}
		if namespace {
			for i := range promptResult.Messages {
				if promptResult.Messages[i].Content.Resource != nil {
					promptResult.Messages[i].Content.Resource.URI = federatedResourceURI(target.tool.ServerID, promptResult.Messages[i].Content.Resource.URI)
				}
				if promptResult.Messages[i].Content.Type == "resource_link" && promptResult.Messages[i].Content.URI != "" {
					promptResult.Messages[i].Content.URI = federatedResourceURI(target.tool.ServerID, promptResult.Messages[i].Content.URI)
				}
			}
		}
		result = promptResult
		return nil
	})
	if refused != nil {
		writeRPCFailure(w, message.ID, *refused)
		return
	}
	writeBoundedRPCResult(w, message.ID, result)
}

func resolvePromptTarget(targets []pinnedServerTarget, namespace bool, requestedName string) (pinnedServerTarget, string, bool) {
	if len(targets) == 0 {
		return pinnedServerTarget{}, "", false
	}
	if !namespace {
		return targets[0], requestedName, true
	}
	prefix, originalName, ok := parseFederatedIdentifier(requestedName)
	if !ok {
		return pinnedServerTarget{}, "", false
	}
	for _, target := range targets {
		if serverPrefix(target.tool.ServerID) == prefix {
			return target, originalName, true
		}
	}
	return pinnedServerTarget{}, "", false
}
