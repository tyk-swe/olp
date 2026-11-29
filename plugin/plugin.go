package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/tyk-swe/olp/plugin/abi"
)

type (
	Capabilities        = abi.Capabilities
	Manifest            = abi.Manifest
	Profile             = abi.Profile
	Hosting             = abi.Hosting
	Envelope            = abi.Envelope
	Rewrite             = abi.Rewrite
	Discovery           = abi.Discovery
	Pagination          = abi.Pagination
	FailureRule         = abi.FailureRule
	Option              = abi.Option
	GrantAuthentication = abi.GrantAuthentication
	GrantStart          = abi.GrantStart
	GrantAuthorization  = abi.GrantAuthorization
	DeviceAuthorization = abi.DeviceAuthorization
	GrantExchange       = abi.GrantExchange
	GrantPoll           = abi.GrantPoll
	Grant               = abi.Grant
	GrantRefresh        = abi.GrantRefresh
	Error               = abi.Error
	SignRequest         = abi.SignRequest
	SignResult          = abi.SignResult
	RouteFeatures       = abi.RoutePredicate
	RouteVerdict        = abi.RouteVerdict
	GuardrailSegment    = abi.GuardrailSegment
	GuardrailRequest    = abi.GuardrailRequest
	GuardrailRedaction  = abi.GuardrailRedaction
	GuardrailVerdict    = abi.GuardrailVerdict
)

const (
	RewriteSet     = abi.RewriteSet
	RewriteDefault = abi.RewriteDefault
	RewriteDelete  = abi.RewriteDelete

	GrantInputSecret      = abi.GrantInputSecret
	CredentialPlaceholder = abi.CredentialPlaceholder
	ModelPlaceholder      = abi.ModelPlaceholder

	ClassCredential    = abi.ClassCredential
	ClassRateLimited   = abi.ClassRateLimited
	ClassRetryable     = abi.ClassRetryable
	ClassTerminal      = abi.ClassTerminal
	ClassContentFilter = abi.ClassContentFilter

	CodeInvalidRequest       = abi.CodeInvalidRequest
	CodeUnknownMethod        = abi.CodeUnknownMethod
	CodeInternal             = abi.CodeInternal
	CodeStateMismatch        = abi.CodeStateMismatch
	CodeOriginNotApproved    = abi.CodeOriginNotApproved
	CodeHTTPFailed           = abi.CodeHTTPFailed
	CodeInvalidGrant         = abi.CodeInvalidGrant
	CodeAuthorizationPending = abi.CodeAuthorizationPending
	CodeSlowDown             = abi.CodeSlowDown
	CodeAccessDenied         = abi.CodeAccessDenied
	CodeExpiredToken         = abi.CodeExpiredToken
)

type Plugin interface {
	Manifest() Manifest
}

type Signer interface {
	Sign(ctx context.Context, request SignRequest) (SignResult, error)
}

type Guardrail interface {
	EvaluateGuardrail(ctx context.Context, request GuardrailRequest) (GuardrailVerdict, error)
}

type RoutePredicate interface {
	MatchRoute(ctx context.Context, features RouteFeatures) (RouteVerdict, error)
}

type GrantEnroller interface {
	StartGrant(ctx context.Context, start GrantStart) (GrantAuthorization, error)
	ExchangeGrant(ctx context.Context, exchange GrantExchange) (Grant, error)
}

type GrantPoller interface {
	PollGrant(ctx context.Context, poll GrantPoll) (Grant, error)
}

type GrantRefresher interface {
	RefreshGrant(ctx context.Context, refresh GrantRefresh) (Grant, error)
}

var registered Plugin

var methods = map[string]func(ctx context.Context, params json.RawMessage) (any, error){
	abi.MethodManifest:       manifest,
	abi.MethodSign:           optional(abi.MethodSign, "A sign request carries the request to sign.", Signer.Sign),
	abi.MethodGrantStart:     optional(abi.MethodGrantStart, invalidParams, GrantEnroller.StartGrant),
	abi.MethodGrantExchange:  optional(abi.MethodGrantExchange, invalidParams, GrantEnroller.ExchangeGrant),
	abi.MethodGrantPoll:      optional(abi.MethodGrantPoll, invalidParams, GrantPoller.PollGrant),
	abi.MethodGrantRefresh:   optional(abi.MethodGrantRefresh, "A grant_refresh call carries the grant to refresh.", GrantRefresher.RefreshGrant),
	abi.MethodGuardrail:      optional(abi.MethodGuardrail, "A guardrail call carries bounded segments.", Guardrail.EvaluateGuardrail),
	abi.MethodRoutePredicate: optional(abi.MethodRoutePredicate, "A route_predicate call carries the request's features.", RoutePredicate.MatchRoute),
}

func Register(p Plugin) {
	if registered != nil {
		panic("plugin: Register called more than once")
	}
	registered = p
}

func handle(ctx context.Context, request abi.Request) (response abi.Response) {
	defer func() {
		if recovered := recover(); recovered != nil {
			Log.ErrorContext(ctx, "plugin panicked", "panic", fmt.Sprint(recovered))
			response = answer(nil, &abi.Error{Code: abi.CodeInternal, Message: "The plugin panicked."})
		}
	}()
	if registered == nil {
		return answer(nil, &abi.Error{Code: abi.CodeInternal, Message: "The module registered no plugin."})
	}
	method, ok := methods[request.Method]
	if !ok {
		return answer(nil, unknownMethod(request.Method))
	}
	result, err := method(ctx, request.Params)
	return answer(result, reported(err))
}

func manifest(context.Context, json.RawMessage) (any, error) {
	m := registered.Manifest()
	if _, signs := registered.(Signer); !signs && slices.ContainsFunc(m.Profiles, func(p Profile) bool { return p.Signing }) {
		return nil, &abi.Error{Code: abi.CodeInternal, Message: "A profile declares signing, but the plugin does not implement Signer."}
	}
	if _, enrolls := registered.(GrantEnroller); !enrolls && slices.ContainsFunc(m.Profiles, func(p Profile) bool { return p.Grant != nil }) {
		return nil, &abi.Error{Code: abi.CodeInternal, Message: "A profile authenticates with a grant, but the plugin does not implement GrantEnroller."}
	}
	if _, guards := registered.(Guardrail); !guards && m.Capabilities.Guardrail {
		return nil, &abi.Error{Code: abi.CodeInternal, Message: "The manifest declares guardrail capability, but the plugin does not implement Guardrail."}
	}
	if _, routes := registered.(RoutePredicate); !routes && m.Capabilities.RoutePredicate {
		return nil, &abi.Error{Code: abi.CodeInternal, Message: "The manifest declares route_predicate capability, but the plugin does not implement RoutePredicate."}
	}
	return m, nil
}

const invalidParams = "The parameters do not match the method."

func optional[I, P, R any](method, invalid string, call func(I, context.Context, P) (R, error)) func(context.Context, json.RawMessage) (any, error) {
	return func(ctx context.Context, params json.RawMessage) (any, error) {
		implementation, ok := registered.(I)
		if !ok {
			return nil, unknownMethod(method)
		}
		var p P
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &abi.Error{Code: abi.CodeInvalidRequest, Message: invalid}
		}
		return call(implementation, ctx, p)
	}
}

func unknownMethod(method string) *abi.Error {
	return &abi.Error{Code: abi.CodeUnknownMethod, Message: "The plugin does not implement " + method + "."}
}

func reported(err error) *abi.Error {
	if err == nil {
		return nil
	}
	if failure, ok := errors.AsType[*abi.Error](err); ok {
		return failure
	}
	return &abi.Error{Code: abi.CodeInternal, Message: err.Error()}
}

func answer(result any, failure *abi.Error) abi.Response {
	response := abi.Response{Error: failure}
	if failure == nil {
		data, err := json.Marshal(result)
		if err != nil {
			response.Error = &abi.Error{Code: abi.CodeInternal, Message: "The plugin's result is not JSON."}
		}
		response.Result = data
	}
	return response
}

func callHost(ctx context.Context, capability string, params any) (json.RawMessage, error) {
	data, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	response := hostCall(ctx, abi.Request{Method: capability, Params: data})
	if response.Error != nil {
		return nil, response.Error
	}
	return response.Result, nil
}
