package connectors

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"

	"github.com/tyk-swe/olp/internal/domain/network"
	"github.com/tyk-swe/olp/internal/domain/ptr"
)

func (config Config) Clone() Config {
	return Config{
		CredentialSource:         config.CredentialSource,
		Network:                  cloneNetwork(config.Network),
		Plugin:                   ptr.Clone(config.Plugin),
		PluginOptions:            maps.Clone(config.PluginOptions),
		ProfileID:                config.ProfileID,
		ProfileRevision:          config.ProfileRevision,
		SemanticHeaders:          maps.Clone(config.SemanticHeaders),
		QuerySettings:            maps.Clone(config.QuerySettings),
		OperationDefaults:        cloneDefaults(config.OperationDefaults),
		Bindings:                 cloneBindings(config.Bindings),
		Kind:                     config.Kind,
		AuthMode:                 config.AuthMode,
		Endpoint:                 config.Endpoint,
		CloudRegion:              config.CloudRegion,
		CloudProject:             config.CloudProject,
		Deployment:               config.Deployment,
		APIVersion:               config.APIVersion,
		VendorID:                 config.VendorID,
		BatchStorage:             ptr.Clone(config.BatchStorage),
		TuningDatasetURIPrefixes: slices.Clone(config.TuningDatasetURIPrefixes),
		DocumentURIPrefixes:      slices.Clone(config.DocumentURIPrefixes),
		SigningService:           config.SigningService,
		CredentialHeaders:        slices.Clone(config.CredentialHeaders),
		Models:                   cloneRawMap(config.Models),
		ObservedPrincipal:        config.ObservedPrincipal,
	}
}

func cloneNetwork(options *network.Options) *network.Options {
	if options == nil {
		return nil
	}
	return &network.Options{
		ProxyURL:                options.ProxyURL,
		TrustRootsPEM:           options.TrustRootsPEM,
		CredentialID:            options.CredentialID,
		ConnectTimeoutMS:        ptr.Clone(options.ConnectTimeoutMS),
		TLSHandshakeTimeoutMS:   ptr.Clone(options.TLSHandshakeTimeoutMS),
		ResponseHeaderTimeoutMS: ptr.Clone(options.ResponseHeaderTimeoutMS),
		IdleConnTimeoutMS:       ptr.Clone(options.IdleConnTimeoutMS),
		MaxIdleConns:            ptr.Clone(options.MaxIdleConns),
		MaxIdleConnsPerHost:     ptr.Clone(options.MaxIdleConnsPerHost),
		MaxConnsPerHost:         ptr.Clone(options.MaxConnsPerHost),
	}
}

func cloneRawMap(values map[string]json.RawMessage) map[string]json.RawMessage {
	if values == nil {
		return nil
	}
	return maps.Collect(func(yield func(string, json.RawMessage) bool) {
		for name, value := range values {
			if !yield(name, bytes.Clone(value)) {
				return
			}
		}
	})
}

func cloneDefaults(values map[string]DefaultSet) map[string]DefaultSet {
	if values == nil {
		return nil
	}
	return maps.Collect(func(yield func(string, DefaultSet) bool) {
		for name, value := range values {
			if !yield(name, DefaultSet{Dialect: value.Dialect, Values: cloneRawMap(value.Values), NativeOptions: cloneRawMap(value.NativeOptions)}) {
				return
			}
		}
	})
}

func cloneBindings(values map[string]Binding) map[string]Binding {
	if values == nil {
		return nil
	}
	return maps.Collect(func(yield func(string, Binding) bool) {
		for name, binding := range values {
			if !yield(name, Binding{
				Model: binding.Model, Deployment: binding.Deployment, PrincipalID: binding.PrincipalID,
				Snapshot: binding.Snapshot, Region: binding.Region, ResourceScope: binding.ResourceScope,
				Defaults: cloneDefaults(binding.Defaults),
			}) {
				return
			}
		}
	})
}
