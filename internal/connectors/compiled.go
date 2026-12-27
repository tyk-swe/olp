package connectors

import (
	"bytes"
	"encoding/json"
	"net/textproto"
	"slices"

	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/vendors"
)

type defaultsKey struct {
	operation string
	model     string
}

type compiledDefaults struct {
	values     map[string]json.RawMessage
	provenance []DefaultProvenance
}

func (d compiledDefaults) clone() (map[string]json.RawMessage, []DefaultProvenance) {
	out := make(map[string]json.RawMessage, len(d.values))
	for name, value := range d.values {
		out[name] = bytes.Clone(value)
	}
	return out, slices.Clone(d.provenance)
}

// CompiledProfile holds immutable, pre-validated connector profile metadata and
// indexed runtime lookups compiled once during Snapshot.Compile.
type CompiledProfile struct {
	profile           Profile
	errorFormat       vendors.ErrorFormat
	operationDefaults map[string]compiledDefaults
	bindingDefaults   map[defaultsKey]compiledDefaults
	models            map[string]string
	reasoningSummary  map[string]bool
	deployments       map[string]struct{}
	credentialHeaders map[string]struct{}
	headerErr         error
}

// CompileProfile validates c and pre-indexes all static runtime lookups.
func (c Config) CompileProfile() (*CompiledProfile, error) {
	c.compiled = nil
	p, err := c.validateProfileUncached()
	if err != nil {
		return nil, err
	}

	compiled := &CompiledProfile{
		profile:     p,
		errorFormat: c.resolveErrorFormat(p),
	}

	if len(c.OperationDefaults) > 0 {
		compiled.operationDefaults = make(map[string]compiledDefaults, len(c.OperationDefaults))
		for operation, providerDefaults := range c.OperationDefaults {
			values, provenance, err := mergeDefaults(p, operation, providerDefaults, DefaultSet{})
			if err != nil {
				return nil, err
			}
			compiled.operationDefaults[operation] = compiledDefaults{values: values, provenance: provenance}
		}
	}

	for model, binding := range c.Bindings {
		for operation, bindingSet := range binding.Defaults {
			if len(bindingSet.Values) == 0 && len(bindingSet.NativeOptions) == 0 {
				continue
			}
			if compiled.bindingDefaults == nil {
				compiled.bindingDefaults = make(map[defaultsKey]compiledDefaults)
			}
			values, provenance, err := mergeDefaults(p, operation, c.OperationDefaults[operation], bindingSet)
			if err != nil {
				return nil, err
			}
			compiled.bindingDefaults[defaultsKey{operation: operation, model: model}] = compiledDefaults{
				values:     values,
				provenance: provenance,
			}
		}
	}

	if len(c.Bindings) > 0 || len(c.Models) > 0 {
		compiled.models = make(map[string]string, max(len(c.Bindings), len(c.Models)))
		compiled.deployments = make(map[string]struct{}, max(len(c.Bindings), len(c.Models)))
		for model, binding := range c.Bindings {
			compiled.models[model] = c.modelUncached(model)
			compiled.deployments[binding.Deployment] = struct{}{}
		}
		if len(c.Models) > 0 {
			compiled.reasoningSummary = make(map[string]bool, len(c.Models))
			for model, raw := range c.Models {
				if _, exists := compiled.models[model]; !exists {
					compiled.models[model] = c.modelUncached(model)
				}
				compiled.deployments[modelDeployment(raw)] = struct{}{}
				if protocols.SupportsReasoningSummary(raw) {
					compiled.reasoningSummary[model] = true
				}
			}
		}
	}

	if len(c.CredentialHeaders) > 0 {
		compiled.credentialHeaders = make(map[string]struct{}, len(c.CredentialHeaders))
		for _, header := range c.CredentialHeaders {
			compiled.credentialHeaders[textproto.CanonicalMIMEHeaderKey(header)] = struct{}{}
		}
	}

	return compiled, nil
}

// WithCompiledProfile attaches a pre-compiled immutable profile to c.
func (c Config) WithCompiledProfile(compiled *CompiledProfile) Config {
	c.compiled = compiled
	return c
}

// SupportsReasoningSummary reports whether model metadata advertises reasoning
// parameters, using the compiled index when available.
func (c Config) SupportsReasoningSummary(model string) bool {
	if c.compiled != nil {
		return c.compiled.reasoningSummary[model]
	}
	return protocols.SupportsReasoningSummary(c.Models[model])
}
