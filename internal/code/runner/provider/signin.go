package provider

import (
	"context"
	"errors"
)

type Prompt struct {
	Type        string   `json:"type"`
	Key         string   `json:"key"`
	Message     string   `json:"message"`
	Placeholder string   `json:"placeholder,omitempty"`
	Options     []Choice `json:"options,omitempty"`
}

type Choice struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Hint  string `json:"hint,omitempty"`
}

type Authorization struct {
	Session      string `json:"session"`
	URL          string `json:"url"`
	Instructions string `json:"instructions"`
	Method       string `json:"method"`
	Opened       bool   `json:"opened"`
}

type signIn struct {
	Provider string            `json:"provider"`
	Method   int               `json:"method"`
	Inputs   map[string]string `json:"inputs"`
	Account  string            `json:"account,omitempty"`
}

func NextPrompt(ctx context.Context, rpc RPC, id string, method int, inputs map[string]string) (*Prompt, error) {
	var result struct{ Prompt *Prompt }
	err := rpc.Call(ctx, "prompt", signIn{id, method, inputs, ""}, &result)
	return result.Prompt, err
}

func Validate(ctx context.Context, rpc RPC, id string, method int, key, value string) (string, error) {
	params := struct {
		Provider string `json:"provider"`
		Method   int    `json:"method"`
		Key      string `json:"key"`
		Value    string `json:"value"`
	}{id, method, key, value}
	var result struct{ Error string }
	err := rpc.Call(ctx, "validate", params, &result)
	return result.Error, err
}

var errSignIn = errors.New("provider sign-in failed")

func Authorize(ctx context.Context, rpc RPC, id string, method int, inputs map[string]string) (Authorization, error) {
	if !validID(id) {
		return Authorization{}, errSignIn
	}
	var result struct {
		OK bool
		Authorization
	}
	if err := rpc.Call(ctx, "authorize", signIn{id, method, inputs, id}, &result); err != nil {
		return Authorization{}, err
	}
	if !result.OK || result.Session == "" {
		return Authorization{}, errSignIn
	}
	return result.Authorization, nil
}

type saved struct {
	OK                bool
	Provider, Account string
}

func (s saved) check(id string) error {
	if !s.OK || s.Provider != id || s.Account != id {
		return errSignIn
	}
	return nil
}

func Callback(ctx context.Context, rpc RPC, id, session, code string) error {
	if !validID(id) || session == "" {
		return errSignIn
	}
	var result saved
	if err := rpc.Call(ctx, "callback", map[string]string{"session": session, "code": code}, &result); err != nil {
		return err
	}
	return result.check(id)
}

func APIKey(ctx context.Context, rpc RPC, id string, method int, inputs map[string]string, key string) error {
	if !validID(id) {
		return errSignIn
	}
	params := struct {
		signIn
		Key string `json:"key"`
	}{signIn{id, method, inputs, id}, key}
	var result saved
	if err := rpc.Call(ctx, "apiKey", params, &result); err != nil {
		return err
	}
	return result.check(id)
}
