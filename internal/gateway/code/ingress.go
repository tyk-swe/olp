package code

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/wire"
	"github.com/tyk-swe/olp/internal/domain/oif"
)

type codeIngress struct {
	path      string
	protocol  code.Protocol
	operation string
	identity  adapter.IdentityPolicy
}

func codeIngressFor(path string) (codeIngress, bool) {
	endpoint, ok := adapter.ForPath(path)
	if !ok {
		return codeIngress{}, false
	}
	return codeIngress{path: path, protocol: endpoint.Protocol, operation: endpoint.Operation, identity: endpoint.Identity}, true
}

func classifyCode(inbound codeIngress, body []byte, headers http.Header, websocket bool) (code.Request, error) {
	switch inbound.protocol {
	case code.ProtocolResponses:
		// Codex also accepts a provider base URL ending in /v1. Validate
		// lineage with the same rules on both Responses paths.
		if inbound.identity == adapter.IdentityCodex || wire.CodexHeaderClient(headers) == adapter.ClientCodex {
			return wire.ClassifyResponses(body, headers, inbound.operation, websocket)
		}
		return wire.ClassifyResponsesWith(body, inbound.operation, websocket, func(root oif.Value) (code.Identity, error) { return wire.RequestIdentity(headers, root) }, headers)
	case code.ProtocolMessages:
		return wire.ClassifyMessages(body, headers)
	case code.ProtocolChat:
		return wire.ClassifyChat(body, headers)
	}
	return code.Request{}, code.Refuse(400, "code_operation_unsupported")
}

func codeConnectionIdentity(policy adapter.IdentityPolicy, headers http.Header) (code.Identity, error) {
	identity, err := func() (code.Identity, error) {
		if policy == adapter.IdentityCodex {
			return wire.CodexConnectionIdentity(headers)
		}
		return wire.ClientIdentity(headers)
	}()
	if err != nil {
		return identity, err
	}
	if identity.Generic() && len(headers.Values("X-Olp-Code-Affinity")) == 0 {
		return identity, code.Refuse(400, "code_identity_invalid")
	}
	return identity, nil
}

func codeObserver(endpoint adapter.Endpoint, chatChoices int64) wire.Observer {
	switch endpoint.Protocol {
	case code.ProtocolResponses:
		return wire.NewResponses(endpoint.Observation == adapter.ObserveCodex)
	case code.ProtocolMessages:
		return wire.NewMessages()
	case code.ProtocolChat:
		return wire.NewChat(chatChoices)
	}
	return nil
}

func codeProbe(method, path string) bool {
	return method == http.MethodHead && path == "api/hello" || method == http.MethodPost && path == "v1/messages/count_tokens"
}
