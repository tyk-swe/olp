package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tyk-swe/olp/plugin"
)

var (
	upstream  = "https://api.example.com/v1"
	authority = "https://login.example.com"
	version   = "0.1.0"
)

type reference struct{}

func (reference) Manifest() plugin.Manifest {
	api := origin(upstream)
	headers := map[string]string{"Authorization": "Token {credential}", "X-Reference-Client": "olp"}
	return plugin.Manifest{
		Name:         "reference",
		Capabilities: plugin.Capabilities{Guardrail: true, RoutePredicate: true},
		Version:      version,
		Description:  "Reference plugin for the OpenLLMProxy plugin SDK.",
		Origins:      slices.Compact([]string{api, origin(authority)}),
		Profiles: []plugin.Profile{{
			ID: "reference-chat", Label: "Reference Chat Completions", Dialect: "openai-chat",
			Hosting: plugin.Hosting{
				Address: upstream,
				Headers: headers,
				Discovery: &plugin.Discovery{Path: "/models", Models: "data", ID: "id",
					Pagination: &plugin.Pagination{Parameter: "page_token", Cursor: "next_page_token"}},
				Classification: []plugin.FailureRule{{Status: 400, Code: "quota_exhausted", Class: plugin.ClassRateLimited}},
			},
		}, {
			ID: "reference-gemini", Label: "Reference Gemini, enveloped", Dialect: "gemini-generate-content",
			Hosting: plugin.Hosting{
				Address: api + "/enveloped/v1beta",
				Headers: headers,
				Envelope: &plugin.Envelope{
					Request:  "request",
					Fields:   map[string]string{"model": "{model}"},
					Response: "response",
				},
				Rewrites: []plugin.Rewrite{
					{Op: plugin.RewriteSet, Path: "/generationConfig/candidateCount", Value: json.RawMessage(`1`)},
					{Op: plugin.RewriteDefault, Path: "/systemInstruction", Value: json.RawMessage(`{"parts":[{"text":"You are the reference assistant."}]}`)},
					{Op: plugin.RewriteDelete, Path: "/generationConfig/seed"},
				},
			},
		}, {
			ID: "reference-signed-chat", Label: "Reference Signed Chat Completions", Dialect: "openai-chat",
			Hosting: plugin.Hosting{Address: upstream, Headers: map[string]string{"X-Reference-Client": "olp"}},
			Signing: true,
		}, {
			ID: "reference-workspace-chat", Label: "Reference workspace Chat Completions", Dialect: "openai-chat",
			Options: []plugin.Option{{
				Name: "workspace", Label: "Workspace", Description: "The upstream workspace that serves this provider.",
				Pattern: "^[a-z0-9][a-z0-9-]{0,39}$",
			}},
			Hosting: plugin.Hosting{
				Address: upstream + "/workspaces/{options.workspace}",
				Headers: headers,
			},
		}, {
			ID: "reference-grant-chat", Label: "Reference Chat Completions with sign-in", Dialect: "openai-chat",
			Grant: &plugin.GrantAuthentication{Facts: []string{"account", "api_base"}},
			Hosting: plugin.Hosting{
				Address: "{grant.api_base}",
				Headers: map[string]string{"Authorization": "Bearer {credential}", "X-Reference-Account": "{grant.account}", "X-Reference-Client": "olp"},
			},
		}, {
			ID: "reference-streaming", Label: "Reference Responses, streaming only", Dialect: "openai-responses",
			Hosting: plugin.Hosting{Address: api + "/streaming/v1", Headers: headers, ForceStreaming: true},
		}, deviceChat()},
	}
}

func (reference) Sign(_ context.Context, r plugin.SignRequest) (plugin.SignResult, error) {
	target, err := url.Parse(r.URL)
	if err != nil {
		return plugin.SignResult{}, err
	}
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(r.Credential))
	mac.Write([]byte(timestamp + "\n" + r.Method + "\n" + target.RequestURI() + "\n"))
	mac.Write(r.Body)
	return plugin.SignResult{Headers: map[string]string{
		"X-Reference-Timestamp": timestamp,
		"X-Reference-Signature": hex.EncodeToString(mac.Sum(nil)),
	}}, nil
}

func (reference) MatchRoute(_ context.Context, f plugin.RouteFeatures) (plugin.RouteVerdict, error) {
	return plugin.RouteVerdict{Match: f.Tools || f.ReasoningEffort == "high" && f.InputTokens >= 4000}, nil
}

func origin(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		panic("reference: " + address + " is not a URL: " + err.Error())
	}
	return u.Scheme + "://" + u.Host
}

func init() { plugin.Register(reference{}) }

func main() {}

func (reference) EvaluateGuardrail(_ context.Context, request plugin.GuardrailRequest) (plugin.GuardrailVerdict, error) {
	for _, segment := range request.Segments {
		if strings.Contains(segment.Text, "forbidden") {
			return plugin.GuardrailVerdict{Action: "block", Categories: []string{"reference.policy"}}, nil
		}
	}
	return plugin.GuardrailVerdict{Action: "pass"}, nil
}
