package source

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/transport"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

const (
	maxBodyBytes   = 4 << 20
	RequestTimeout = 30 * time.Second
)

type Kind = contract.BillingImportSource

type Polling struct {
	Today           time.Time
	ImportedThrough *time.Time
	Endpoint        string
	Client          func(endpoint string) (*http.Client, error)
}

type Cloud struct {
	Today      time.Time
	Earliest   time.Time
	Completed  []time.Time
	Resume     *Resume
	Failures   int
	Client     func(endpoint string) (*http.Client, error)
	Auth       *transport.Auth
	S3Endpoint string
}

type Inputs interface {
	Polling(ctx context.Context) (Polling, error)
	Cloud(ctx context.Context) (Cloud, error)
}

type Scope struct {
	kind Kind
	body json.RawMessage
}

func (s Scope) JSON() json.RawMessage { return s.body }

func (s Scope) Digest() [32]byte { return sha256.Sum256(s.body) }

func (s Scope) Source() Source { return Source{kind: s.kind} }

type Credential struct {
	kind Kind
	body string
}

type Import struct {
	Scope Scope

	openAIScope    openAIScope
	anthropicScope anthropicScope
	awsScope       awsScope
	azureScope     azureScope
	googleScope    googleScope

	apiKey     apiKey
	awsCred    awsCredential
	azureCred  azureCredential
	googleCred googleCredential
}

func (i Import) Read(ctx context.Context, in Inputs, emit func(Period) error) (*Resume, error) {
	switch i.Scope.kind {
	case contract.BillingImportSourceOpenaiCosts:
		req, err := in.Polling(ctx)
		if err != nil {
			return nil, err
		}
		return readPolling(ctx, req, emit, func(ctx context.Context, client *http.Client, endpoint string, from, to time.Time) (Days, error) {
			return readOpenAICosts(ctx, client, endpoint, i.openAIScope, i.apiKey, from, to)
		})
	case contract.BillingImportSourceAnthropicCostReport:
		req, err := in.Polling(ctx)
		if err != nil {
			return nil, err
		}
		return readPolling(ctx, req, emit, func(ctx context.Context, client *http.Client, endpoint string, from, to time.Time) (Days, error) {
			return readAnthropicCosts(ctx, client, endpoint, i.anthropicScope, i.apiKey, from, to)
		})
	case contract.BillingImportSourceAwsCur:
		req, err := in.Cloud(ctx)
		if err != nil {
			return nil, err
		}
		return readAWS(ctx, req, i.awsScope, i.awsCred, emit)
	case contract.BillingImportSourceAzureCostManagement:
		req, err := in.Cloud(ctx)
		if err != nil {
			return nil, err
		}
		return readAzure(ctx, req, i.azureScope, i.azureCred, emit)
	case contract.BillingImportSourceGoogleBigquery:
		req, err := in.Cloud(ctx)
		if err != nil {
			return nil, err
		}
		return readGoogle(ctx, req, i.googleScope, i.googleCred, emit)
	default:
		return nil, fail(CodeResponse, fmt.Errorf("unsupported billing source %q", i.Scope.kind))
	}
}

type Source struct {
	kind Kind
}

func For(providerKind connectors.Kind) (Source, error) {
	switch providerKind {
	case connectors.KindOpenAI:
		return Source{kind: contract.BillingImportSourceOpenaiCosts}, nil
	case connectors.KindAnthropic:
		return Source{kind: contract.BillingImportSourceAnthropicCostReport}, nil
	case connectors.KindBedrock:
		return Source{kind: contract.BillingImportSourceAwsCur}, nil
	case connectors.KindAzureOpenAI:
		return Source{kind: contract.BillingImportSourceAzureCostManagement}, nil
	case connectors.KindVertexAI:
		return Source{kind: contract.BillingImportSourceGoogleBigquery}, nil
	default:
		return Source{}, problem.Invalid("billing_import", fmt.Sprintf("Billing imports are not supported for provider kind %q.", providerKind))
	}
}

func Lookup(kind Kind) (Source, bool) {
	if sourceFamily(kind) == "" {
		return Source{}, false
	}
	return Source{kind: kind}, true
}

func sourceFamily(kind Kind) string {
	switch kind {
	case contract.BillingImportSourceOpenaiCosts, contract.BillingImportSourceAnthropicCostReport:
		return "api_key"
	case contract.BillingImportSourceAwsCur:
		return "aws"
	case contract.BillingImportSourceAzureCostManagement:
		return "azure"
	case contract.BillingImportSourceGoogleBigquery:
		return "google"
	default:
		return ""
	}
}

func (s Source) Kind() Kind { return s.kind }

func (s Source) Scope(raw json.RawMessage) (Scope, error) {
	var parsed any
	var err error
	switch s.kind {
	case contract.BillingImportSourceOpenaiCosts:
		parsed, err = parseOpenAIScope(raw)
	case contract.BillingImportSourceAnthropicCostReport:
		parsed, err = parseAnthropicScope(raw)
	case contract.BillingImportSourceAwsCur:
		parsed, err = parseAWSScope(raw)
	case contract.BillingImportSourceAzureCostManagement:
		parsed, err = parseAzureScope(raw)
	case contract.BillingImportSourceGoogleBigquery:
		parsed, err = parseGoogleScope(raw)
	default:
		return Scope{}, problem.Invalid("billing_import", fmt.Sprintf("unsupported billing source %q", s.kind))
	}
	if err != nil {
		return Scope{}, err
	}
	encoded, err := json.Marshal(parsed)
	return Scope{kind: s.kind, body: encoded}, err
}

func (s Source) Credential(raw json.RawMessage) (Credential, error) {
	text, err := s.input(raw)
	if err != nil {
		return Credential{}, err
	}
	return s.Secret(text)
}

func (s Source) Secret(text string) (Credential, error) {
	var parsed any
	var err error
	switch s.kind {
	case contract.BillingImportSourceOpenaiCosts, contract.BillingImportSourceAnthropicCostReport:
		parsed, err = parseAPIKey(text)
	case contract.BillingImportSourceAwsCur:
		parsed, err = parseAWSCredential(text)
	case contract.BillingImportSourceAzureCostManagement:
		parsed, err = parseAzureCredential(text)
	case contract.BillingImportSourceGoogleBigquery:
		parsed, err = parseGoogleCredential(text)
	default:
		return Credential{}, problem.Invalid("billing_import", fmt.Sprintf("unsupported billing source %q", s.kind))
	}
	if err != nil {
		return Credential{}, err
	}
	body, err := json.Marshal(parsed)
	return Credential{kind: s.kind, body: string(body)}, err
}

func (s Source) Stored(data []byte) (Credential, error) {
	text, err := s.unwrap(data)
	if err != nil {
		return Credential{}, err
	}
	return s.Secret(text)
}

func (s Source) Open(rawScope json.RawMessage, stored []byte) (Import, error) {
	text, err := s.unwrap(stored)
	if err != nil {
		return Import{}, fail(CodeCredential, err)
	}
	var imp Import
	var scope Scope
	switch s.kind {
	case contract.BillingImportSourceOpenaiCosts:
		imp.openAIScope, err = parseOpenAIScope(rawScope)
		scope, err = marshalScope(s.kind, imp.openAIScope, err)
		if err != nil {
			return Import{}, err
		}
		imp.apiKey, err = parseAPIKey(text)
	case contract.BillingImportSourceAnthropicCostReport:
		imp.anthropicScope, err = parseAnthropicScope(rawScope)
		scope, err = marshalScope(s.kind, imp.anthropicScope, err)
		if err != nil {
			return Import{}, err
		}
		imp.apiKey, err = parseAPIKey(text)
	case contract.BillingImportSourceAwsCur:
		imp.awsScope, err = parseAWSScope(rawScope)
		scope, err = marshalScope(s.kind, imp.awsScope, err)
		if err != nil {
			return Import{}, err
		}
		imp.awsCred, err = parseAWSCredential(text)
	case contract.BillingImportSourceAzureCostManagement:
		imp.azureScope, err = parseAzureScope(rawScope)
		scope, err = marshalScope(s.kind, imp.azureScope, err)
		if err != nil {
			return Import{}, err
		}
		imp.azureCred, err = parseAzureCredential(text)
	case contract.BillingImportSourceGoogleBigquery:
		imp.googleScope, err = parseGoogleScope(rawScope)
		scope, err = marshalScope(s.kind, imp.googleScope, err)
		if err != nil {
			return Import{}, err
		}
		imp.googleCred, err = parseGoogleCredential(text)
	default:
		return Import{}, fail(CodeResponse, fmt.Errorf("unsupported billing source %q", s.kind))
	}
	if err != nil {
		return Import{}, fail(CodeCredential, fmt.Errorf("invalid %s import credential: %w", s.kind, err))
	}
	imp.Scope = scope
	return imp, nil
}

func marshalScope(kind Kind, value any, err error) (Scope, error) {
	if err == nil {
		var encoded []byte
		encoded, err = json.Marshal(value)
		if err == nil {
			return Scope{kind: kind, body: encoded}, nil
		}
	}
	return Scope{}, fail(CodeResponse, fmt.Errorf("invalid %s import configuration: %w", kind, err))
}

func (s Source) input(raw json.RawMessage) (string, error) {
	switch s.kind {
	case contract.BillingImportSourceOpenaiCosts, contract.BillingImportSourceAnthropicCostReport:
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return "", problem.Invalid("credential", "credential must be a string")
		}
		return text, nil
	case contract.BillingImportSourceGoogleBigquery:
		return googleCredentialInput(raw)
	default:
		return string(raw), nil
	}
}

type sealed struct {
	Source     Kind            `json:"source"`
	Credential json.RawMessage `json:"credential"`
}

func (c Credential) Seal() ([]byte, error) {
	return json.Marshal(sealed{Source: c.kind, Credential: json.RawMessage(c.body)})
}

var errIncompatible = errors.New("the stored credential belongs to another billing source")

func (s Source) unwrap(data []byte) (string, error) {
	var stored sealed
	if err := json.Unmarshal(data, &stored); err != nil {
		return "", err
	}
	family := sourceFamily(s.kind)
	if family == "" || sourceFamily(stored.Source) != family {
		return "", errIncompatible
	}
	if len(stored.Credential) == 0 {
		return "", errors.New("stored billing credential is missing")
	}
	return s.input(stored.Credential)
}
