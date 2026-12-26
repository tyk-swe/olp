package catalog

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tyk-swe/olp/internal/platform/signing"
)

var (
	//go:embed catalog.json
	document []byte
	//go:embed catalog.json.sig
	signature []byte
)

type Signed struct {
	Catalog            *Catalog
	SHA256             string
	KeyID              string
	index, byCanonical map[string]map[string]*Model
}

type Match string

const (
	MatchID        Match = "id"
	MatchAlias     Match = "alias"
	MatchCanonical Match = "canonical_model"
)

func Load(document, signature []byte, keys signing.Keyring) (*Signed, error) {
	keyID, err := keys.Verify(document, signature)
	if err != nil {
		return nil, fmt.Errorf("reference catalog signature: %w", err)
	}
	return decodeVerifiedCatalog(document, keyID)
}

var embeddedLoaded atomic.Pointer[Signed]

var verifiedEmbedded = sync.OnceValues(func() (string, error) {
	keys, err := signing.Trusted()
	if err != nil {
		return "", err
	}
	keyID, err := keys.Verify(document, signature)
	if err != nil {
		return "", fmt.Errorf("reference catalog signature: %w", err)
	}
	return keyID, nil
})

func decodeVerifiedCatalog(document []byte, keyID string) (*Signed, error) {
	c, err := Decode(document)
	if err != nil {
		return nil, err
	}
	if err := c.Validate(); err != nil {
		return nil, fmt.Errorf("reference catalog: %w", err)
	}
	digest := sha256.Sum256(document)
	signed := &Signed{Catalog: c, SHA256: hex.EncodeToString(digest[:]), KeyID: keyID,
		index: map[string]map[string]*Model{}, byCanonical: map[string]map[string]*Model{}}
	for i := range c.Vendors {
		vendor := &c.Vendors[i]
		names, canonicals := map[string]*Model{}, map[string]*Model{}
		for j := range vendor.Models {
			model := &vendor.Models[j]
			names[model.ID] = model
			for _, alias := range model.Aliases {
				names[alias] = model
			}
			if _, named := canonicals[model.CanonicalModel]; !named && model.CanonicalModel != "" {
				canonicals[model.CanonicalModel] = model
			}
		}
		signed.index[vendor.ID], signed.byCanonical[vendor.ID] = names, canonicals
	}
	return signed, nil
}

var Embedded = sync.OnceValues(func() (*Signed, error) {
	keyID, err := verifiedEmbedded()
	if err != nil {
		return nil, err
	}
	signed, err := decodeVerifiedCatalog(document, keyID)
	if err != nil {
		return nil, err
	}
	embeddedLoaded.Store(signed)
	return signed, nil
})

// Decodes only the estimation section so token counters avoid holding the full catalog in memory.
var EmbeddedEstimation = sync.OnceValues(func() ([]Estimation, error) {
	if loaded := embeddedLoaded.Load(); loaded != nil {
		return loaded.Catalog.Estimation, nil
	}
	if _, err := verifiedEmbedded(); err != nil {
		return nil, err
	}
	var section struct {
		Estimation []Estimation `json:"estimation"`
	}
	if err := json.Unmarshal(document, &section); err != nil {
		return nil, fmt.Errorf("reference catalog estimation: %w", err)
	}
	return section.Estimation, nil
})

func (s *Signed) Source() string { return "catalog@" + s.SHA256 }

func (s *Signed) Lookup(vendorID string, names ...string) (*Model, Match, bool) {
	models := s.index[vendorID]
	for _, name := range names {
		if name == "" {
			continue
		}
		if model, ok := models[name]; ok {
			if model.ID == name {
				return model, MatchID, true
			}
			return model, MatchAlias, true
		}
	}
	for _, name := range names {
		if model, ok := s.byCanonical[vendorID][name]; ok {
			return model, MatchCanonical, true
		}
	}
	return nil, "", false
}

func (s *Signed) Lifecycle(vendorID string, names ...string) *LifecycleView {
	if s == nil {
		return nil
	}
	if model, _, ok := s.Lookup(vendorID, names...); ok {
		return model.Lifecycle.View()
	}
	return nil
}

type ReferencePriceView struct {
	Currency              string  `json:"currency"`
	Operation             string  `json:"operation"`
	InputPerMillion       *string `json:"input_per_million"`
	OutputPerMillion      *string `json:"output_per_million"`
	CachedInputPerMillion *string `json:"cached_input_per_million"`
}

func (s *Signed) ReferencePrice(vendorID string, names ...string) *ReferencePriceView {
	if s == nil || s.Catalog == nil {
		return nil
	}
	if model, _, ok := s.Lookup(vendorID, names...); ok {
		return model.ReferencePriceView(s.Catalog.Currency)
	}
	return nil
}

func (m *Model) ReferencePriceView(currency string) *ReferencePriceView {
	if m == nil {
		return nil
	}
	var selected *Price
	for i := range m.Prices {
		p := &m.Prices[i]
		if p.InputPerMillion == nil && p.OutputPerMillion == nil {
			continue
		}
		if p.Operation == "generation" {
			selected = p
			break
		}
		if selected == nil {
			selected = p
		}
	}
	if selected == nil {
		return nil
	}
	view := &ReferencePriceView{
		Currency:  currency,
		Operation: selected.Operation,
	}
	if selected.InputPerMillion != nil {
		view.InputPerMillion = new(string(*selected.InputPerMillion))
	}
	if selected.OutputPerMillion != nil {
		view.OutputPerMillion = new(string(*selected.OutputPerMillion))
	}
	if selected.CachedInputPerMillion != nil {
		view.CachedInputPerMillion = new(string(*selected.CachedInputPerMillion))
	}
	return view
}

type LifecycleView struct {
	DeprecatedAt *string `json:"deprecated_at"`
	RetiresAt    *string `json:"retires_at"`
	Replacement  *string `json:"replacement"`
	Source       string  `json:"source"`
}

func (l *Lifecycle) View() *LifecycleView {
	if l == nil {
		return nil
	}
	view := &LifecycleView{Source: l.Provenance.SourceURL}
	if l.DeprecatedAt != nil {
		view.DeprecatedAt = new(string(*l.DeprecatedAt))
	}
	if l.RetiresAt != nil {
		view.RetiresAt = new(string(*l.RetiresAt))
	}
	if l.Replacement != "" {
		view.Replacement = new(l.Replacement)
	}
	return view
}

func (s *Signed) ModelCount() int {
	n := 0
	for _, vendor := range s.Catalog.Vendors {
		n += len(vendor.Models)
	}
	return n
}

type Summary struct {
	APIVersion  string `json:"api_version"`
	PublishedAt string `json:"published_at"`
	SHA256      string `json:"sha256"`
	KeyID       string `json:"key_id"`
	VendorCount int    `json:"vendor_count"`
	ModelCount  int    `json:"model_count"`
}

func (s *Signed) Summary() Summary {
	return Summary{APIVersion: s.Catalog.APIVersion, PublishedAt: s.Catalog.PublishedAt.UTC().Format(time.RFC3339), SHA256: s.SHA256, KeyID: s.KeyID,
		VendorCount: len(s.Catalog.Vendors), ModelCount: s.ModelCount()}
}
