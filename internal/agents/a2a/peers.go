package a2a

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"iter"
	"mime"
	"net/http"
	"net/url"
	"time"

	protocol "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/tyk-swe/olp/internal/agents"
	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

const maxCardBytes = 1 << 20

type Peers struct {
	egress      *egress.Policy
	credentials func(context.Context, string) ([]byte, error)
}

func NewPeers(policy *egress.Policy, credentials func(context.Context, string) ([]byte, error)) *Peers {
	return &Peers{egress: policy, credentials: credentials}
}

func (p *Peers) credential(ctx context.Context, definition agent.Definition, oauth []byte) ([]byte, error) {
	if len(oauth) > 0 {
		return append([]byte(nil), oauth...), nil
	}
	if definition.OAuth != nil || definition.CredentialID == nil {
		return nil, nil
	}
	if p.credentials == nil {
		return nil, agents.ErrCredential
	}
	credential, err := p.credentials(ctx, *definition.CredentialID)
	if err != nil || len(credential) == 0 {
		clear(credential)
		return nil, agents.ErrCredential
	}
	return credential, nil
}

func (p *Peers) Card(ctx context.Context, definition agent.Definition) (protocol.AgentCard, error) {
	credential, err := p.credential(ctx, definition, nil)
	defer clear(credential)
	if err != nil {
		return protocol.AgentCard{}, err
	}
	return loadCard(ctx, p.egress, definition, credential)
}

func (p *Peers) ValidateCard(ctx context.Context, definition agent.Definition) error {
	_, err := p.Card(ctx, definition)
	return err
}

func (p *Peers) Open(ctx context.Context, definition agent.Definition, oauth []byte, validateCard bool) (agents.Peer, error) {
	if !supportedProtocol(definition.Protocol) || p.egress == nil {
		return nil, agents.ErrInternal
	}
	if definition.OAuth != nil && len(oauth) == 0 {
		return nil, agents.ErrCredential
	}
	if _, err := p.egress.ValidateEndpoint(definition.Endpoint); err != nil {
		return nil, err
	}
	credential, err := p.credential(ctx, definition, oauth)
	defer clear(credential)
	if err != nil {
		return nil, err
	}
	var card protocol.AgentCard
	if validateCard {
		card, err = loadCard(ctx, p.egress, definition, credential)
		if err != nil {
			return nil, err
		}
	}
	base := p.egress.Client(30 * time.Second)
	client := &http.Client{Transport: limitedTransport{Base: base.Transport}, CheckRedirect: base.CheckRedirect, Jar: base.Jar, Timeout: base.Timeout}
	return &peer{transport: a2aclient.NewJSONRPCTransport(definition.Endpoint, client), credential: string(credential), streaming: card.Capabilities.Streaming}, nil
}

func loadCard(ctx context.Context, policy *egress.Policy, definition agent.Definition, credential []byte) (protocol.AgentCard, error) {
	if policy == nil {
		return protocol.AgentCard{}, errors.New("egress unavailable")
	}
	endpoint, err := policy.ValidateEndpoint(definition.Endpoint)
	if err != nil {
		return protocol.AgentCard{}, err
	}
	client := policy.Client(30 * time.Second)
	primaryURL := (&url.URL{Scheme: endpoint.Scheme, Host: endpoint.Host, Path: endpoint.Path + "/.well-known/agent-card.json"}).String()
	body, status, err := fetchCardBody(ctx, client, primaryURL, credential)
	if err != nil && endpoint.Path != "" && (status == http.StatusNotFound || status == http.StatusMethodNotAllowed) {
		fallbackURL := (&url.URL{Scheme: endpoint.Scheme, Host: endpoint.Host, Path: "/.well-known/agent-card.json"}).String()
		body, _, err = fetchCardBody(ctx, client, fallbackURL, credential)
	}
	if err != nil {
		return protocol.AgentCard{}, err
	}
	digest := sha256.Sum256(body)
	if hex.EncodeToString(digest[:]) != definition.CardDigest {
		return protocol.AgentCard{}, errors.New("card changed")
	}
	if !supportedProtocol(definition.Protocol) {
		return protocol.AgentCard{}, errors.New("unsupported protocol")
	}
	var parsed protocol.AgentCard
	if err := json.Unmarshal(body, &parsed); err != nil {
		return protocol.AgentCard{}, errors.New("invalid card")
	}
	for _, binding := range parsed.SupportedInterfaces {
		if binding != nil && binding.URL == definition.Endpoint && binding.ProtocolBinding == protocol.TransportProtocolJSONRPC && binding.ProtocolVersion == protocol.Version {
			return parsed, nil
		}
	}
	return protocol.AgentCard{}, errors.New("interface not declared")
}

func fetchCardBody(ctx context.Context, client *http.Client, cardURL string, credential []byte) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cardURL, nil)
	if err != nil {
		return nil, 0, err
	}
	if len(credential) > 0 {
		req.Header.Set("Authorization", "Bearer "+string(credential))
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, errors.New("card response")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxCardBytes+1))
	if err != nil || len(body) > maxCardBytes {
		return nil, resp.StatusCode, errors.New("card size")
	}
	return body, resp.StatusCode, nil
}

type peer struct {
	transport  a2aclient.Transport
	credential string
	streaming  bool
}

func (p *peer) headers(capability string) a2aclient.ServiceParams {
	h := a2aclient.ServiceParams{"A2A-Version": {string(protocol.Version)}}
	if p.credential != "" {
		h["Authorization"] = []string{"Bearer " + p.credential}
	}
	if capability != "" {
		h["X-OLP-Task-Capability"] = []string{capability}
	}
	return h
}

func (p *peer) Streaming() bool { return p.streaming }
func (p *peer) Close()          { _ = p.transport.Destroy() }

func (p *peer) Send(ctx context.Context, request *protocol.SendMessageRequest, capability string) (protocol.SendMessageResult, error) {
	return p.transport.SendMessage(ctx, p.headers(capability), request)
}

func (p *peer) Stream(ctx context.Context, request *protocol.SendMessageRequest, capability string) iter.Seq2[protocol.Event, error] {
	return func(yield func(protocol.Event, error) bool) {
		next, stop := iter.Pull2(p.transport.SendStreamingMessage(ctx, p.headers(capability), request))
		defer stop()
		event, err, ok := next()
		if !ok {
			return
		}
		if err != nil {
			yield(nil, err)
			return
		}
		if request.Message.TaskID == "" {
			switch event.(type) {
			case *protocol.Task, *protocol.Message:
			default:
				yield(nil, agents.ErrInvalidStream)
				return
			}
		}
		if !yield(event, nil) {
			return
		}
		for {
			nextEvent, nextErr, more := next()
			if !more {
				return
			}
			if !yield(nextEvent, nextErr) || nextErr != nil {
				return
			}
		}
	}
}

func (p *peer) Get(ctx context.Context, request *protocol.GetTaskRequest) (*protocol.Task, error) {
	return p.transport.GetTask(ctx, p.headers(""), request)
}

func (p *peer) Cancel(ctx context.Context, request *protocol.CancelTaskRequest) (*protocol.Task, error) {
	return p.transport.CancelTask(ctx, p.headers(""), request)
}

func (p *peer) Subscribe(ctx context.Context, request *protocol.SubscribeToTaskRequest) iter.Seq2[protocol.Event, error] {
	return p.transport.SubscribeToTask(ctx, p.headers(""), request)
}

type limitedTransport struct{ Base http.RoundTripper }

func (t limitedTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := t.Base.RoundTrip(request)
	if err != nil {
		return nil, err
	}
	mediaType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if mediaType == "text/event-stream" {
		return limitedResponse(response, &boundedEventBody{ReadCloser: response.Body}, response.ContentLength), nil
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(response.Body, maxRPCBytes+1))
	if err != nil || len(data) > maxRPCBytes {
		return nil, errors.New("upstream response size")
	}
	return limitedResponse(response, io.NopCloser(bytes.NewReader(data)), int64(len(data))), nil
}

func limitedResponse(response *http.Response, body io.ReadCloser, length int64) *http.Response {
	return &http.Response{Status: response.Status, StatusCode: response.StatusCode, Proto: response.Proto, ProtoMajor: response.ProtoMajor, ProtoMinor: response.ProtoMinor, Header: response.Header, Body: body, ContentLength: length, TransferEncoding: response.TransferEncoding, Close: response.Close, Uncompressed: response.Uncompressed, Trailer: response.Trailer, Request: response.Request, TLS: response.TLS}
}

// Event framing must persist across reads because network chunks can split SSE lines.
type boundedEventBody struct {
	io.ReadCloser
	size    int
	hasLine bool
}

func (b *boundedEventBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	for i, value := range p[:n] {
		b.size++
		if b.size > maxRPCBytes {
			return i, agents.ErrStreamSize
		}
		switch value {
		case '\n':
			if !b.hasLine {
				b.size = 0
			}
			b.hasLine = false
		case '\r':
		default:
			b.hasLine = true
		}
	}
	return n, err
}
