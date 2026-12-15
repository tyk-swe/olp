package agent

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
)

type Provider struct {
	accountRef []byte
	modelURLs  []string
	ID         string            `json:"id"`
	NPM        string            `json:"npm"`
	API        string            `json:"api,omitempty"`
	Methods    []protocol.Method `json:"methods"`
	Models     []Model           `json:"models"`
	Options    []protocol.Option `json:"options,omitempty"`
	SignedIn   bool              `json:"signedIn"`
	Usage      bool              `json:"usage"`
	Checkin    bool              `json:"checkin"`
	Actions    bool              `json:"actions"`
	Renews     bool              `json:"renews"`
	FellBack   bool              `json:"fellBack,omitempty"`
}

func (p Provider) AccountIdentity(fingerprint string) string {
	if len(p.accountRef) == 0 {
		return ""
	}
	scope := []byte(fingerprint + "\x00" + p.ID + "\x00")
	return uuid.NewHash(sha256.New(), uuid.NameSpaceOID, append(scope, p.accountRef...), 8).String()
}

type Model struct {
	ID       string        `json:"id"`
	Protocol code.Protocol `json:"protocol"`
	NPM      string        `json:"npm"`
	URL      string        `json:"url,omitempty"`
	APIID    string        `json:"apiId"`
	Context  int           `json:"context"`
	Output   int           `json:"output"`
}

type plugin struct {
	Spec    string          `json:"spec"`
	Target  string          `json:"target"`
	Options json.RawMessage `json:"options"`
}

func initProviders(ctx context.Context, client rpc, spec string, options json.RawMessage) ([]Provider, error) {
	return initialize(ctx, client, spec, options, "/plugin", "/runtime", "/state")
}

func (c Config) initProviders(ctx context.Context, client rpc, state string) ([]Provider, error) {
	if c.Container == nil {
		return initProviders(ctx, client, c.Spec, c.Options)
	}
	return initialize(ctx, client, c.Spec, c.Options, c.Sandbox.Plugin, c.Sandbox.Runtime, state)
}

func initialize(ctx context.Context, client rpc, spec string, options json.RawMessage, target, runtime, state string) ([]Provider, error) {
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
	}{[]plugin{{spec, target, options}}, filepath.Join(runtime, "pi.js"), state, filepath.Join(state, "auth.json"), filepath.Join(runtime, "models.json")}
	var result struct {
		Plugins []struct {
			Spec     string
			Error    string
			Provides []string
		}
	}
	if err := client.Call(ctx, "init", params, &result); err != nil {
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
		if err := client.Call(ctx, "setProviderOptions", map[string]map[string]json.RawMessage{"options": chosen}, nil); err != nil {
			return nil, err
		}
	}
	rows, err := discover(ctx, client, "")
	if err == nil && len(rows) == 0 {
		return nil, errors.New("plugin returned no providers")
	}
	return rows, err
}

func listProvider(ctx context.Context, client rpc, providerID string) (Provider, error) {
	if !validID(providerID) {
		return Provider{}, errors.New("invalid provider ID")
	}
	rows, err := discover(ctx, client, providerID)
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

			models = append(models, m)
		}
	}
	return models
}

func discover(ctx context.Context, client rpc, id string) ([]Provider, error) {
	var rows []struct {
		Provider
		Models    []listedModel `json:"models"`
		AccountID string        `json:"accountId"`
		Accounts  []struct{ Key, AccountID string }
	}
	if err := client.Call(ctx, "providers", listingArgs(id), &rows); err != nil {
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
		for _, m := range row.Models {
			if m.URL != "" {
				p.modelURLs = append(p.modelURLs, m.URL)
			}
		}
		if p.API == "" {
			for _, m := range p.Models {
				if _, _, fallback := route(p.ID, m); m.URL == "" && fallback != "" {
					p.modelURLs = append(p.modelURLs, fallback)
				}
			}
		}
		out = append(out, p)
	}
	return out, nil
}

type account struct {
	Provider string `json:"provider"`
	Account  string `json:"account"`
	Asked    bool   `json:"asked,omitempty"`
	ID       string `json:"id,omitempty"`
}

func accountCall[T any](ctx context.Context, client rpc, method string, params account) (T, error) {
	var result T
	if !validID(params.Provider) {
		return result, errors.New("invalid provider ID")
	}
	if err := client.Call(ctx, method, params, &result); err != nil {
		var zero T
		return zero, err
	}
	return result, nil
}
