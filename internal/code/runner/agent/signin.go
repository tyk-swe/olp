package agent

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/code/runner/provider"
	"github.com/tyk-swe/olp/internal/domain/ids"
)

type login struct {
	method int
	inputs map[string]string
	step   string
	prompt provider.Prompt
	auth   provider.Authorization
	key    bool
}

func (a *Agent) signIn(ctx context.Context, in protocol.Command) (protocol.Result, error) {
	if in.Kind == "cancel" {
		if in.Step != "" && (a.login == nil || a.login.step != in.Step) {
			return protocol.Result{}, errInvalid
		}
		a.login = nil
		return protocol.Result{}, nil
	}
	if in.Kind == "start" {
		if a.login != nil || in.Method < 0 || in.Method >= len(a.current.Methods) {
			return protocol.Result{}, errInvalid
		}
		kind := a.current.Methods[in.Method].Type
		if kind != "api" && kind != "oauth" {
			return protocol.Result{}, errInvalid
		}
		if a.cfg.Pairing.Placement == protocol.Paired && saveIdentity(a.cfg.AccountDir, pendingLogin) != nil {
			return protocol.Result{}, errFailed
		}
		return a.advance(ctx, login{method: in.Method, inputs: map[string]string{}})
	}
	if a.login == nil || a.login.step != in.Step {
		return protocol.Result{}, errInvalid
	}
	pending := *a.login
	a.login = nil
	return a.answer(ctx, pending, in.Answer)
}

func (a *Agent) ask(next login, message string) (protocol.Result, error) {
	pending := next
	pending.step = ids.New()
	a.login = &pending
	prompt := next.prompt
	prompt.Options = slices.Clone(next.prompt.Options)
	return protocol.Result{Step: pending.step, Prompt: &prompt, URL: pending.auth.URL, Message: message}, nil
}

func (a *Agent) advance(ctx context.Context, l login) (protocol.Result, error) {
	id := a.current.ID
	prompt, err := provider.NextPrompt(ctx, a.rpc, id, l.method, l.inputs)
	if err != nil {
		return protocol.Result{}, errFailed
	}
	next := login{method: l.method, inputs: l.inputs}
	if prompt != nil {
		if _, seen := l.inputs[prompt.Key]; seen || prompt.Key == "" {
			return protocol.Result{}, errFailed
		}
		next.prompt = *prompt
		return a.ask(next, "")
	}
	method := a.current.Methods[l.method]
	if method.Type == "api" {
		if method.Keyless || method.KeyAsked {
			return a.apiKey(ctx, l, "")
		}
		next.key = true
		next.prompt = provider.Prompt{Type: "password", Key: "key", Message: "API key", Placeholder: method.Placeholder}
		return a.ask(next, "")
	}
	auth, err := provider.Authorize(ctx, a.rpc, id, l.method, l.inputs)
	if err != nil {
		return protocol.Result{}, errFailed
	}
	next.auth = auth
	switch auth.Method {
	case "code":
		next.prompt = provider.Prompt{Type: "text", Key: "code", Message: "Authorization code"}
	case "auto":
		next.prompt = provider.Prompt{Type: "confirm", Key: "confirm", Message: "Confirm after signing in"}
	default:
		return protocol.Result{}, errFailed
	}
	return a.ask(next, auth.Instructions)
}

func (a *Agent) answer(ctx context.Context, l login, value string) (protocol.Result, error) {
	if l.auth.Session != "" {
		code := value
		if l.auth.Method == "auto" {
			code = ""
		} else if strings.TrimSpace(value) == "" {
			return a.ask(l, "Enter an authorization code")
		}
		if provider.Callback(ctx, a.rpc, a.current.ID, l.auth.Session, code) != nil {
			return protocol.Result{}, errFailed
		}
		return a.complete(ctx)
	}
	if l.key {
		if strings.TrimSpace(value) == "" {
			return a.ask(l, "Enter an API key")
		}
		return a.apiKey(ctx, l, value)
	}
	if l.prompt.Type == "select" && !slices.ContainsFunc(l.prompt.Options, func(c provider.Choice) bool { return c.Value == value }) {
		return a.ask(l, "Choose a listed option")
	}
	message, err := provider.Validate(ctx, a.rpc, a.current.ID, l.method, l.prompt.Key, value)
	if err != nil {
		return protocol.Result{}, errFailed
	}
	if message != "" {
		return a.ask(l, "Invalid answer")
	}
	inputs := maps.Clone(l.inputs)
	inputs[l.prompt.Key] = value
	return a.advance(ctx, login{method: l.method, inputs: inputs})
}

func (a *Agent) apiKey(ctx context.Context, l login, key string) (protocol.Result, error) {
	if provider.APIKey(ctx, a.rpc, a.current.ID, l.method, l.inputs, key) != nil {
		return protocol.Result{}, errFailed
	}
	return a.complete(ctx)
}

func (a *Agent) complete(ctx context.Context) (protocol.Result, error) {
	p, err := provider.List(ctx, a.rpc, a.current.ID)
	if err != nil || !p.SignedIn {
		a.rpc = nil
		return protocol.Result{}, errFailed
	}
	id, err := a.bindIdentity(p)
	if err != nil {
		a.rpc = nil
		return protocol.Result{}, err
	}
	a.current, a.identity = p, id
	a.mismatch = false
	return protocol.Result{}, nil
}

func (a *Agent) bindIdentity(p provider.Provider) (string, error) {
	if !p.SignedIn {
		return "", nil
	}
	id := p.AccountIdentity(a.cfg.Pairing.Fingerprint)
	if id == "" {
		id = ids.New()
	}
	if a.cfg.Pairing.Placement == protocol.Paired {
		return id, saveIdentity(a.cfg.AccountDir, id)
	}
	return id, nil
}
