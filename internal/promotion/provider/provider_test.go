package provider

import (
	"slices"
	"strings"
	"testing"

	"github.com/oapi-codegen/nullable"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/providers"
)

func TestProviderPromotion(t *testing.T) {
	t.Parallel()

	source := Entry{Name: "source", Project: new("Main"), Models: []providers.DraftModel{{UpstreamModel: "z"}, {UpstreamModel: "a", Enabled: true}}, Slots: []Slot{
		{Name: "backup", Position: 1, Weight: 5, Credential: Unbound{}},
		{Name: "main", Default: true, Enabled: true, Weight: 10, Credential: Bound{}, AllowedRoutes: []string{"west", "east"}},
	}}
	source.Configuration.Kind = connectors.KindPlugin
	source.Configuration.ProfileID = "example"
	source.Configuration.ProfileRevision = strings.Repeat("a", 64)
	source.Configuration.AuthMode = connectors.AuthAPIKey
	entries, err := Render([]Entry{source})
	if err != nil {
		t.Fatal(err)
	}
	entry := entries[0]
	if entry.Models[0].UpstreamModel != "a" || entry.Models[0].DisplayName != "a" || entry.Slots[0].Name != "main" ||
		entry.Slots[0].CredentialRef.GetOrEmpty() != "source/main" ||
		!slices.Equal(entry.Slots[0].Restrictions.AllowedRoutes, []string{"east", "west"}) {
		t.Fatalf("export %+v", entry)
	}
	names := promotion.NamesOf(contract.ConfigurationDocument{Projects: []contract.ConfigurationProjectEntry{{Name: "main"}}})
	parsed, err := Parse(entry, names, Deps{})
	if err != nil {
		t.Fatal(err)
	}
	if !parsed.projectDeclared || len(parsed.Slots) != 2 || parsed.Slots[0].Credential != (Bound{}) ||
		parsed.Slots[1].Credential != (Unbound{}) {
		t.Fatalf("parsed %+v", parsed)
	}
	for _, tc := range []struct {
		extra providers.DraftModel
		same  bool
	}{
		{providers.DraftModel{UpstreamModel: "removed"}, true},
		{providers.DraftModel{UpstreamModel: "removed", Enabled: true}, false},
	} {
		current := source
		current.Models = append(slices.Clone(source.Models), tc.extra)
		if same, err := unchanged(parsed, parsed.Configuration, current); err != nil || same != tc.same {
			t.Errorf("removed model %+v: %v %v", tc.extra, same, err)
		}
	}
	duplicate := entry
	duplicate.Name = "SOURCE"
	if _, err := ParseAll([]contract.ConfigurationProviderEntry{entry, duplicate}, names, Deps{}); err == nil {
		t.Error("accepted duplicate provider")
	}
	duplicateModel := entry
	duplicateModel.Models = []contract.ConfigurationModelEntry{entry.Models[0], entry.Models[0]}
	if _, err := Parse(duplicateModel, names, Deps{}); err == nil {
		t.Error("accepted duplicate model")
	}
	main, backup := entry.Slots[0], entry.Slots[1]
	noDefault, twoDefaults := main, backup
	noDefault.IsDefault = false
	twoDefaults.IsDefault = true
	samePosition, sameName, zeroWeight := backup, backup, backup
	samePosition.Position = main.Position
	sameName.Name = main.Name
	zeroWeight.Weight = 0
	localKey, wrongRef, missingRef := main, main, main
	localKey.Restrictions.AllowedApiKeys = []string{"key"}
	wrongRef.CredentialRef = nullable.NewNullableWithValue("other/main")
	missingRef.CredentialRef = nil
	for name, slots := range map[string][]contract.ConfigurationSlotEntry{
		"no default":          {noDefault, backup},
		"two defaults":        {main, twoDefaults},
		"position":            {main, samePosition},
		"name":                {main, sameName},
		"weight":              {main, zeroWeight},
		"local key":           {localKey, backup},
		"wrong reference":     {wrongRef, backup},
		"missing credentials": {missingRef, backup},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bad := entry
			bad.Slots = slots
			if _, err := Parse(bad, names, Deps{}); err == nil {
				t.Errorf("accepted %s", name)
			}
		})
	}
}

func TestSlotClaimsRespectGrantOwnership(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		credential SlotCredential
		secret     string
		ok         bool
	}{
		{Bound{}, "value", true}, {Bound{}, "", false}, {Bound{}, strings.Repeat("x", promotion.MaxSecret+1), false}, {Grant{}, "value", false},
	} {
		entry := Entry{Name: "source", Slots: []Slot{{Name: "main", Credential: tc.credential}}}
		bindings := promotion.Bindings{"source/main": promotion.Sealed{Secret: tc.secret}}
		if err := promotion.Claimed(bindings, Claims([]Entry{entry})); (err == nil) != tc.ok {
			t.Errorf("%T length %d: %v", tc.credential, len(tc.secret), err)
		}
	}
}
