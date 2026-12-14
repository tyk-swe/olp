package provider

import (
	"context"
	"errors"
)

type account struct {
	Provider string `json:"provider"`
	Account  string `json:"account"`
	Asked    bool   `json:"asked,omitempty"`
	ID       string `json:"id,omitempty"`
}

func accountCall[T any](ctx context.Context, rpc RPC, method string, params account) (T, error) {
	var result T
	if !validID(params.Provider) {
		return result, errors.New("invalid provider ID")
	}
	if err := rpc.Call(ctx, method, params, &result); err != nil {
		var zero T
		return zero, err
	}
	return result, nil
}

type UsageResult struct {
	Plan    string        `json:"plan"`
	Until   string        `json:"until"`
	Renew   string        `json:"renew"`
	Balance string        `json:"balance"`
	SignIn  string        `json:"signIn"`
	Windows []UsageWindow `json:"windows"`
	Actions []UsageAction `json:"actions,omitempty"`
	NotRead bool          `json:"notRead,omitempty"`
}

type UsageWindow struct {
	Name      string   `json:"name"`
	Used      *float64 `json:"used"`
	ResetsAt  string   `json:"resetsAt"`
	ResetSecs int64    `json:"resetSecs"`
	Display   string   `json:"display"`
	Amount    float64  `json:"amount"`
	Limit     float64  `json:"limit"`
	Unit      string   `json:"unit"`
	Span      float64  `json:"span"`
	Model     string   `json:"model,omitempty"`
	Models    []string `json:"models,omitempty"`
	NotModels []string `json:"notModels,omitempty"`
	Balance   *float64 `json:"balance,omitempty"`
}

type UsageAction struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Confirm string `json:"confirm,omitempty"`
}

func Usage(ctx context.Context, rpc RPC, id string) (UsageResult, error) {
	result, err := accountCall[struct {
		UsageResult
		Error string
	}](ctx, rpc, "usage", account{Provider: id, Account: id, Asked: true})
	if err == nil && result.Error != "" {
		return result.UsageResult, errors.New("provider usage failed")
	}
	return result.UsageResult, err
}

type CheckinResult struct {
	Outcome string  `json:"outcome"`
	Credit  float64 `json:"credit"`
	Streak  int     `json:"streak"`
	Message string  `json:"message"`
	Until   string  `json:"until"`
}

func Checkin(ctx context.Context, rpc RPC, id string) (CheckinResult, error) {
	return accountCall[CheckinResult](ctx, rpc, "checkin", account{Provider: id, Account: id})
}

type ActionResult struct {
	Message string `json:"message"`
	URL     string `json:"url,omitempty"`
}

func Action(ctx context.Context, rpc RPC, id, actionID string) (ActionResult, error) {
	return accountCall[ActionResult](ctx, rpc, "action", account{Provider: id, Account: id, ID: actionID})
}

type Renewal struct {
	Due     bool `json:"due"`
	Renewed bool `json:"renewed"`
	Waiting bool `json:"waiting"`
	Gone    bool `json:"gone"`
}

func KeepSignedIn(ctx context.Context, rpc RPC, id string) (Renewal, error) {
	result, err := accountCall[struct {
		Renewal
		Error string
	}](ctx, rpc, "keepSignedIn", account{Provider: id, Account: id})
	if err == nil && result.Error != "" {
		return result.Renewal, errors.New("provider renewal failed")
	}
	return result.Renewal, err
}
