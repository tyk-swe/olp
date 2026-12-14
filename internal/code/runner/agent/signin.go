package agent

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/domain/ids"
)

type loginStep uint8

const (
	loginStepMethod loginStep = iota
	loginStepOAuth
	loginStepPrompt
)

type login struct {
	method int
	inputs map[string]string
	step   string
	prompt protocol.Prompt
	auth   Authorization
	stage  loginStep
}

func (a *Agent) signIn(ctx context.Context, in protocol.Command) (protocol.Result, error) {
	if in.Kind == protocol.KindCancel {
		if in.Step != "" && (a.login == nil || a.login.step != in.Step) {
			return protocol.Result{}, errInvalid
		}
		a.login = nil
		return protocol.Result{}, nil
	}
	if in.Kind == protocol.KindStart {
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
	var result struct{ Prompt *protocol.Prompt }
	if err := a.rpc.Call(ctx, "prompt", signIn{id, l.method, l.inputs, ""}, &result); err != nil {
		return protocol.Result{}, errFailed
	}
	next := login{method: l.method, inputs: l.inputs}
	if prompt := result.Prompt; prompt != nil {
		if _, seen := l.inputs[prompt.Key]; seen || prompt.Key == "" {
			return protocol.Result{}, errFailed
		}
		next.stage = loginStepPrompt
		next.prompt = *prompt
		return a.ask(next, "")
	}
	method := a.current.Methods[l.method]
	if method.Type == "api" {
		if method.Keyless || method.KeyAsked {
			return a.apiKey(ctx, l, "")
		}
		next.stage = loginStepMethod
		next.prompt = protocol.Prompt{Type: "password", Key: "key", Message: "API key", Placeholder: method.Placeholder}
		return a.ask(next, "")
	}
	var auth struct {
		OK bool
		Authorization
	}
	err := a.rpc.Call(ctx, "authorize", signIn{id, l.method, l.inputs, id}, &auth)
	if err != nil || !auth.OK || auth.Session == "" {
		return protocol.Result{}, errFailed
	}
	next.stage = loginStepOAuth
	next.auth = auth.Authorization
	switch auth.Method {
	case "code":
		next.prompt = protocol.Prompt{Type: "text", Key: "code", Message: "Authorization code"}
	case "auto":
		next.prompt = protocol.Prompt{Type: "confirm", Key: "confirm", Message: "Confirm after signing in"}
	default:
		return protocol.Result{}, errFailed
	}
	return a.ask(next, auth.Instructions)
}

func (a *Agent) answer(ctx context.Context, l login, value string) (protocol.Result, error) {
	switch l.stage {
	case loginStepOAuth:
		code := value
		if l.auth.Method == "auto" {
			code = ""
		} else if strings.TrimSpace(value) == "" {
			return a.ask(l, "Enter an authorization code")
		}
		params := map[string]string{"session": l.auth.Session, "code": code}
		if !saveAccount(ctx, a.rpc, "callback", params, a.current.ID) {
			return protocol.Result{}, errFailed
		}
		return a.complete(ctx)
	case loginStepMethod:
		if strings.TrimSpace(value) == "" {
			return a.ask(l, "Enter an API key")
		}
		return a.apiKey(ctx, l, value)
	case loginStepPrompt:
		return a.answerPrompt(ctx, l, value)
	default:
		return protocol.Result{}, errInvalid
	}
}

func (a *Agent) answerPrompt(ctx context.Context, l login, value string) (protocol.Result, error) {
	if l.prompt.Type == "select" && !slices.ContainsFunc(l.prompt.Options, func(c protocol.Choice) bool { return c.Value == value }) {
		return a.ask(l, "Choose a listed option")
	}
	params := struct {
		Provider string `json:"provider"`
		Method   int    `json:"method"`
		Key      string `json:"key"`
		Value    string `json:"value"`
	}{a.current.ID, l.method, l.prompt.Key, value}
	var result struct{ Error string }
	if err := a.rpc.Call(ctx, "validate", params, &result); err != nil {
		return protocol.Result{}, errFailed
	}
	if result.Error != "" {
		return a.ask(l, "Invalid answer")
	}
	inputs := maps.Clone(l.inputs)
	inputs[l.prompt.Key] = value
	return a.advance(ctx, login{method: l.method, inputs: inputs})
}

func (a *Agent) apiKey(ctx context.Context, l login, key string) (protocol.Result, error) {
	id := a.current.ID
	params := struct {
		signIn
		Key string `json:"key"`
	}{signIn{id, l.method, l.inputs, id}, key}
	if !saveAccount(ctx, a.rpc, "apiKey", params, id) {
		return protocol.Result{}, errFailed
	}
	return a.complete(ctx)
}

func (a *Agent) complete(ctx context.Context) (protocol.Result, error) {
	p, err := listProvider(ctx, a.rpc, a.current.ID)
	if err != nil || !p.SignedIn {
		_ = a.shutdown()
		return protocol.Result{}, errFailed
	}
	id, err := a.bindIdentity(p)
	if err != nil {
		_ = a.shutdown()
		return protocol.Result{}, err
	}
	a.current, a.identity = p, id
	a.mismatch = false
	return protocol.Result{}, nil
}

func (a *Agent) bindIdentity(p Provider) (string, error) {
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

type Authorization struct {
	Session      string `json:"session"`
	URL          string `json:"url"`
	Instructions string `json:"instructions"`
	Method       string `json:"method"`
}

type signIn struct {
	Provider string            `json:"provider"`
	Method   int               `json:"method"`
	Inputs   map[string]string `json:"inputs"`
	Account  string            `json:"account,omitempty"`
}

func saveAccount[T any](ctx context.Context, client rpc, method string, params T, id string) bool {
	var result struct {
		OK                bool
		Provider, Account string
	}
	return client.Call(ctx, method, params, &result) == nil && result.OK && result.Provider == id && result.Account == id
}
