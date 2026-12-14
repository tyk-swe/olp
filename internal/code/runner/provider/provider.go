package provider

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/runner/host"
)

type RPC interface {
	Call(ctx context.Context, method string, params any, result any) error
	Fetch(ctx context.Context, in host.FetchRequest) (*http.Response, error)
}

type Provider struct {
	accountRef   []byte
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	NPM          string   `json:"npm"`
	API          string   `json:"api,omitempty"`
	Methods      []Method `json:"methods"`
	Models       []Model  `json:"models"`
	Options      []Option `json:"options,omitempty"`
	SignedIn     bool     `json:"signedIn"`
	Usage        bool     `json:"usage"`
	UsageCmdOnly bool     `json:"usageCmdOnly,omitempty"`
	Checkin      bool     `json:"checkin"`
	Actions      bool     `json:"actions"`
	Renews       bool     `json:"renews"`
	RenewLead    int64    `json:"renewLead,omitempty"`
	FellBack     bool     `json:"fellBack,omitempty"`
}

func (p Provider) AccountIdentity(fingerprint string) string {
	if len(p.accountRef) == 0 {
		return ""
	}
	scope := []byte(fingerprint + "\x00" + p.ID + "\x00")
	return uuid.NewHash(sha256.New(), uuid.NameSpaceOID, append(scope, p.accountRef...), 8).String()
}

type Model struct {
	ID        string        `json:"id"`
	Name      string        `json:"name"`
	Protocol  code.Protocol `json:"protocol"`
	NPM       string        `json:"npm"`
	URL       string        `json:"url,omitempty"`
	APIID     string        `json:"apiId"`
	Context   int           `json:"context"`
	Input     int           `json:"input"`
	Output    int           `json:"output"`
	Reasoning bool          `json:"reasoning"`
	Image     bool          `json:"image"`
	Cost      *Cost         `json:"cost,omitempty"`
	pin       modelPin
}

type modelPin struct {
	provider, base, id, apiID, npm, url string
	protocol                            code.Protocol
}

func pinFor(p Provider, m Model) modelPin {
	return modelPin{p.ID, p.API, m.ID, m.APIID, m.NPM, m.URL, m.Protocol}
}

type Cost struct {
	Input  float64 `json:"input"`
	Output float64 `json:"output"`
	Cache  struct {
		Read  float64 `json:"read"`
		Write float64 `json:"write"`
	} `json:"cache"`
}

type Method struct {
	Type        string `json:"type"`
	Label       string `json:"label"`
	Placeholder string `json:"placeholder,omitempty"`
	Keyless     bool   `json:"keyless,omitempty"`
	KeyAsked    bool   `json:"keyAsked,omitempty"`
}

type Option struct {
	Key           string `json:"key"`
	Label         string `json:"label"`
	Description   string `json:"description,omitempty"`
	Default       bool   `json:"default"`
	Confirm       string `json:"confirm,omitempty"`
	FiltersModels bool   `json:"filtersModels,omitempty"`
	Placement     string `json:"placement,omitempty"`
}

type plugin struct {
	Spec    string          `json:"spec"`
	Target  string          `json:"target"`
	Options json.RawMessage `json:"options"`
}

func Init(ctx context.Context, rpc RPC, spec string, options json.RawMessage) ([]Provider, error) {
	if len(options) == 0 {
		return initialize(ctx, rpc, spec, json.RawMessage("{}"))
	}
	return initialize(ctx, rpc, spec, options)
}

func initialize(ctx context.Context, rpc RPC, spec string, options json.RawMessage) ([]Provider, error) {
	var values map[string]json.RawMessage
	if strings.TrimSpace(spec) == "" || json.Unmarshal(options, &values) != nil || values == nil {
		return nil, errors.New("expected a plugin spec and options object")
	}
	params := struct {
		Plugins       []plugin `json:"plugins"`
		PiPath        string   `json:"piPath"`
		Directory     string   `json:"directory"`
		AuthPath      string   `json:"authPath"`
		ModelsDevPath string   `json:"modelsDevPath"`
	}{[]plugin{{spec, "/plugin", options}}, "/runtime/pi.js", "/state", "/state/auth.json", "/runtime/models.json"}
	var result struct {
		Plugins []struct {
			Spec     string
			Error    string
			Provides []string
		}
	}
	if err := rpc.Call(ctx, "init", params, &result); err != nil {
		return nil, err
	}
	if len(result.Plugins) != 1 || result.Plugins[0].Spec != spec || result.Plugins[0].Error != "" || len(result.Plugins[0].Provides) == 0 {
		return nil, errors.New("plugin did not load a provider")
	}
	if len(values) > 0 {
		chosen := make(map[string]json.RawMessage)
		for _, id := range result.Plugins[0].Provides {
			chosen[id] = options
		}
		if err := rpc.Call(ctx, "setProviderOptions", map[string]map[string]json.RawMessage{"options": chosen}, nil); err != nil {
			return nil, err
		}
	}
	rows, err := discover(ctx, rpc, "")
	if err == nil && len(rows) == 0 {
		return nil, errors.New("plugin returned no providers")
	}
	return rows, err
}

func List(ctx context.Context, rpc RPC, providerID string) (Provider, error) {
	if !validID(providerID) {
		return Provider{}, errors.New("invalid provider ID")
	}
	rows, err := discover(ctx, rpc, providerID)
	if err != nil {
		return Provider{}, err
	}
	if len(rows) == 1 {
		return rows[0], nil
	}
	return Provider{}, errors.New("provider not found")
}

func validID(id string) bool {
	return strings.TrimSpace(id) != "" && !strings.Contains(id, "#") && id != "new"
}

func listingArgs(id string) map[string][]string {
	if id == "" {
		return map[string][]string{}
	}
	return map[string][]string{"only": {}, "ask": {id}, "refresh": {id}}
}

type listedModel struct {
	Model
	Also        []string
	Outputs     []string
	OutputsSaid bool
	Decides     bool
}

func textModels(p Provider, listed []listedModel) []Model {
	type key struct {
		id       string
		protocol code.Protocol
	}
	seen := make(map[key]bool)
	models := make([]Model, 0, len(listed))
	for _, row := range listed {
		if strings.TrimSpace(row.ID) == "" || row.Decides || (row.OutputsSaid && !slices.Contains(row.Outputs, "text")) {
			continue
		}
		for _, npm := range append([]string{cmp.Or(row.NPM, p.NPM)}, row.Also...) {
			m := row.Model
			m.NPM, m.APIID = npm, cmp.Or(row.APIID, row.ID)
			protocol, _, _ := route(p.ID, m)
			k := key{m.ID, protocol}
			if protocol == "" || seen[k] {
				continue
			}
			seen[k] = true
			m.Protocol = protocol
			m.pin = pinFor(p, m)
			models = append(models, m)
		}
	}
	return models
}

func discover(ctx context.Context, rpc RPC, id string) ([]Provider, error) {
	var rows []struct {
		Provider
		Models    []listedModel `json:"models"`
		AccountID string        `json:"accountId"`
		Accounts  []struct{ Key, AccountID string }
	}
	if err := rpc.Call(ctx, "providers", listingArgs(id), &rows); err != nil {
		return nil, err
	}
	out := make([]Provider, 0, len(rows))
	signedIn := false
	for _, row := range rows {
		p := row.Provider
		if p.SignedIn && signedIn {
			return nil, errors.New("multiple providers signed in")
		}
		signedIn = signedIn || p.SignedIn
		if id != "" && p.ID != id {
			continue
		}
		if !validID(p.ID) || len(row.Accounts) > 1 || (len(row.Accounts) == 1 && row.Accounts[0].Key != p.ID) {
			return nil, errors.New("invalid provider account")
		}
		ref := row.AccountID
		if ref == "" && len(row.Accounts) == 1 {
			ref = row.Accounts[0].AccountID
		}
		if ref != "" {
			digest := sha256.Sum256([]byte(ref))
			p.accountRef = digest[:]
		}
		p.Models = textModels(p, row.Models)
		out = append(out, p)
	}
	return out, nil
}
