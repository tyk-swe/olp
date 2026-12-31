package mcp

import (
	"context"
	"errors"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/mcp/sessions"
	"github.com/tyk-swe/olp/internal/mcp/upstream"
	"github.com/tyk-swe/olp/internal/routing"
	"sync"
	"time"
)

const (
	initializeCertifyTimeout = 10 * time.Second
	maxConcurrentCertifies   = 4
)

func certifyTransport(ctx context.Context, peer upstream.Upstream, credential []byte, pinnedDigest string) sessions.Certification {
	err := upstream.VerifyCatalogDigest(ctx, peer, credential, pinnedDigest)
	if err == nil {
		return sessions.Certified
	}
	if errors.Is(err, upstream.ErrCatalogDrifted) {
		return sessions.Drifted
	}
	return sessions.Invalid
}

type serverCertification struct {
	state        sessions.Certification
	capabilities sessions.ServerCapabilities
}

func (s *Server) certifyToolsetServers(ctx context.Context, authority keyauthority.Authority, toolsets []resolvedToolset) (map[string]sessions.Certification, map[string]sessions.ServerCapabilities) {
	representatives := map[string]routing.MCPToolsetTool{}
	for _, resolved := range toolsets {
		for _, tool := range resolved.tools {
			if _, ok := representatives[tool.ServerID]; !ok {
				representatives[tool.ServerID] = tool
			}
		}
	}
	tools := make([]routing.MCPToolsetTool, 0, len(representatives))
	for _, tool := range representatives {
		tools = append(tools, tool)
	}
	results := make([]serverCertification, len(tools))
	ctx, cancel := context.WithTimeout(ctx, initializeCertifyTimeout)
	defer cancel()
	slots := make(chan struct{}, maxConcurrentCertifies)
	var pending sync.WaitGroup
	for index, tool := range tools {
		pending.Go(func() {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-ctx.Done():
				results[index] = serverCertification{state: sessions.Invalid}
				return
			}
			results[index] = s.executor.certifyServer(ctx, authority, tool)
		})
	}
	pending.Wait()
	certified := make(map[string]sessions.Certification, len(tools))
	capabilities := make(map[string]sessions.ServerCapabilities, len(tools))
	for index, tool := range tools {
		certified[tool.ServerID] = results[index].state
		if results[index].capabilities.Resources || results[index].capabilities.Prompts {
			capabilities[tool.ServerID] = results[index].capabilities
		}
	}
	return certified, capabilities
}

func (s *Executor) certifyServer(ctx context.Context, authority keyauthority.Authority, tool routing.MCPToolsetTool) serverCertification {
	if s == nil || s.connect == nil {
		return serverCertification{state: sessions.Invalid}
	}
	credential, failure := s.loadCredential(ctx, authority, tool)
	if failure != nil {
		return serverCertification{state: sessions.Invalid}
	}
	if credential != nil {
		defer clear(credential)
	}
	transport, err := s.connect(ctx, tool.Endpoint, credential, upstream.TransportOptions{ClientName: "openllmproxy-certifier", Timeout: initializeCertifyTimeout, Transport: tool.Transport, Stdio: tool.Stdio, CompiledOpenAPI: tool.OpenAPI})
	if err != nil {
		return serverCertification{state: sessions.Invalid}
	}
	defer transport.Close(context.WithoutCancel(ctx))
	caps := transport.Capabilities()
	return serverCertification{
		state: certifyTransport(ctx, transport, credential, tool.CatalogDigest),
		capabilities: sessions.ServerCapabilities{
			Resources: caps.Resources,
			Prompts:   caps.Prompts,
		},
	}
}
