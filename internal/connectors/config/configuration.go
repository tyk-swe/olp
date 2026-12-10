package config

import (
	"encoding/json"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

type Identity[T string | *string] struct {
	CredentialSource string                   `json:"credential_source,omitempty"`
	ProfileID        string                   `json:"profile_id"`
	ProfileRevision  string                   `json:"profile_revision"`
	Kind             connectors.Kind          `json:"kind"`
	AuthMode         connectors.AuthMode      `json:"auth_mode"`
	Endpoint         T                        `json:"endpoint"`
	CloudRegion      T                        `json:"cloud_region"`
	CloudProject     T                        `json:"cloud_project"`
	BatchStorage     *connectors.BatchStorage `json:"batch_storage,omitempty"`
	Deployment       T                        `json:"deployment"`
	APIVersion       T                        `json:"api_version"`
}

type Options[T string | *string] struct {
	TuningDatasetURIPrefixes []string                         `json:"tuning_dataset_uri_prefixes,omitempty"`
	DocumentURIPrefixes      []string                         `json:"document_uri_prefixes,omitempty"`
	Network                  *egress.ConnectionOptions        `json:"network,omitempty"`
	SemanticHeaders          map[string]string                `json:"semantic_headers,omitempty" httpwire:"nonnull"`
	QuerySettings            map[string]string                `json:"query_settings,omitempty" httpwire:"nonnull"`
	OperationDefaults        map[string]connectors.DefaultSet `json:"operation_defaults,omitempty" httpwire:"nonnull"`
	Bindings                 map[string]connectors.Binding    `json:"bindings,omitempty" httpwire:"nonnull"`
	CredentialHeaders        []string                         `json:"credential_headers"`
	Models                   map[string]json.RawMessage       `json:"models"`
	VendorID                 T                                `json:"vendor_id"`
	PluginOptions            map[string]string                `json:"plugin_options,omitempty"`
}

func (c Identity[T]) StringIdentity() Identity[string] {
	return Identity[string]{
		CredentialSource: c.CredentialSource,
		ProfileID:        c.ProfileID,
		ProfileRevision:  c.ProfileRevision,
		Kind:             c.Kind,
		AuthMode:         c.AuthMode,
		Endpoint:         Value(c.Endpoint),
		CloudRegion:      Value(c.CloudRegion),
		CloudProject:     Value(c.CloudProject),
		BatchStorage:     ptr.Clone(c.BatchStorage),
		Deployment:       Value(c.Deployment),
		APIVersion:       Value(c.APIVersion),
	}
}

func (c Identity[T]) PointerIdentity() Identity[*string] {
	return Identity[*string]{
		CredentialSource: c.CredentialSource,
		ProfileID:        c.ProfileID,
		ProfileRevision:  c.ProfileRevision,
		Kind:             c.Kind,
		AuthMode:         c.AuthMode,
		Endpoint:         optional(Value(c.Endpoint)),
		CloudRegion:      optional(Value(c.CloudRegion)),
		CloudProject:     optional(Value(c.CloudProject)),
		BatchStorage:     ptr.Clone(c.BatchStorage),
		Deployment:       optional(Value(c.Deployment)),
		APIVersion:       optional(Value(c.APIVersion)),
	}
}

func (c Identity[T]) Connector(options Options[T], plugin *connectors.PluginProfile, credentialSource, principal string) connectors.Config {
	return connectors.Config{
		Network: options.Network, Plugin: plugin, ProfileID: c.ProfileID, ProfileRevision: c.ProfileRevision,
		SemanticHeaders: options.SemanticHeaders, QuerySettings: options.QuerySettings,
		OperationDefaults: options.OperationDefaults, Bindings: options.Bindings,
		PluginOptions: options.PluginOptions, Kind: c.Kind, AuthMode: c.AuthMode,
		Endpoint: Value(c.Endpoint), CloudRegion: Value(c.CloudRegion), CloudProject: Value(c.CloudProject),
		BatchStorage: c.BatchStorage, TuningDatasetURIPrefixes: options.TuningDatasetURIPrefixes,
		DocumentURIPrefixes: options.DocumentURIPrefixes, Deployment: Value(c.Deployment), APIVersion: Value(c.APIVersion),
		VendorID: Value(options.VendorID), CredentialHeaders: options.CredentialHeaders, Models: options.Models,
		ObservedPrincipal: principal, CredentialSource: credentialSource,
	}
}

func (o Options[T]) Clone() Options[T] {
	cloned := (connectors.Config{
		Network: o.Network, SemanticHeaders: o.SemanticHeaders, QuerySettings: o.QuerySettings,
		OperationDefaults: o.OperationDefaults, Bindings: o.Bindings,
		TuningDatasetURIPrefixes: o.TuningDatasetURIPrefixes, DocumentURIPrefixes: o.DocumentURIPrefixes,
		CredentialHeaders: o.CredentialHeaders, Models: o.Models, PluginOptions: o.PluginOptions,
	}).Clone()
	return Options[T]{
		TuningDatasetURIPrefixes: cloned.TuningDatasetURIPrefixes,
		DocumentURIPrefixes:      cloned.DocumentURIPrefixes,
		Network:                  cloned.Network,
		SemanticHeaders:          cloned.SemanticHeaders,
		QuerySettings:            cloned.QuerySettings,
		OperationDefaults:        cloned.OperationDefaults,
		Bindings:                 cloned.Bindings,
		CredentialHeaders:        cloned.CredentialHeaders,
		Models:                   cloned.Models,
		VendorID:                 cloneValue(o.VendorID),
		PluginOptions:            cloned.PluginOptions,
	}
}

func (o Options[T]) StringOptions() Options[string] {
	cloned := o.Clone()
	return Options[string]{
		TuningDatasetURIPrefixes: cloned.TuningDatasetURIPrefixes,
		DocumentURIPrefixes:      cloned.DocumentURIPrefixes,
		Network:                  cloned.Network,
		SemanticHeaders:          cloned.SemanticHeaders,
		QuerySettings:            cloned.QuerySettings,
		OperationDefaults:        cloned.OperationDefaults,
		Bindings:                 cloned.Bindings,
		CredentialHeaders:        cloned.CredentialHeaders,
		Models:                   cloned.Models,
		VendorID:                 Value(cloned.VendorID),
		PluginOptions:            cloned.PluginOptions,
	}
}

func (o Options[T]) PointerOptions() Options[*string] {
	cloned := o.Clone()
	return Options[*string]{
		TuningDatasetURIPrefixes: cloned.TuningDatasetURIPrefixes,
		DocumentURIPrefixes:      cloned.DocumentURIPrefixes,
		Network:                  cloned.Network,
		SemanticHeaders:          cloned.SemanticHeaders,
		QuerySettings:            cloned.QuerySettings,
		OperationDefaults:        cloned.OperationDefaults,
		Bindings:                 cloned.Bindings,
		CredentialHeaders:        cloned.CredentialHeaders,
		Models:                   cloned.Models,
		VendorID:                 optional(Value(cloned.VendorID)),
		PluginOptions:            cloned.PluginOptions,
	}
}

func optional(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func cloneValue[T string | *string](value T) T {
	if p, ok := any(value).(*string); ok {
		if cloned, ok := any(ptr.Clone(p)).(T); ok {
			return cloned
		}
	}
	return value
}

func Value[T string | *string](value T) string {
	switch v := any(value).(type) {
	case string:
		return v
	case *string:
		if v != nil {
			return *v
		}
	}
	return ""
}
