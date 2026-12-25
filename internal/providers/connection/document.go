package connection

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"net/textproto"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/connectors/transport"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/domain/vendors"
	"github.com/tyk-swe/olp/internal/routing"
)

type Options struct {
	config.Options[*string]
	Limits            *routing.Limits               `json:"limits"`
	Commitment        *routing.Commitment           `json:"commitment,omitempty"`
	HealthProbe       *routing.HealthProbe          `json:"health_probe,omitempty"`
	HealthPolicy      *routing.HealthPolicyOverride `json:"health_policy,omitempty"`
	SharedTokenQuotas []routing.SharedTokenQuota    `json:"shared_token_quotas,omitempty"`
}

type Configuration struct {
	config.Identity[*string]
	Options Options `json:"options"`
}

func Decode(raw []byte) (Configuration, error) {
	var decoded Configuration
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return Configuration{}, err
	}
	return decoded.Normalized(), nil
}

func (c Configuration) Normalized() Configuration {
	normalized := c
	normalized.ProfileID, normalized.ProfileRevision = connectors.ProfileDefaults(c.Kind, c.ProfileID, c.ProfileRevision)
	normalized.Endpoint = normalized.defaultedEndpoint()
	normalized.Options = c.Options.normalized(c.Kind)
	return normalized
}

func (c Configuration) defaultedEndpoint() *string {
	if c.Endpoint != nil && *c.Endpoint != "" {
		return c.Endpoint
	}
	endpoint := transport.Endpoints().DefaultProfileEndpoint(c.Kind, c.ProfileID, config.Value(c.CloudRegion), config.Value(c.CloudProject))
	if endpoint == "" {
		return c.Endpoint
	}
	return new(endpoint)
}

func (o Options) normalized(kind connectors.Kind) Options {
	normalized := o
	normalized.CredentialHeaders = normalizeHeaders(o.CredentialHeaders)
	normalized.Models = ptr.NonNilMap(o.Models)
	normalized.PluginOptions = setOptions(o.PluginOptions)
	normalized.VendorID = DefaultVendor(kind, o.VendorID)
	if o.HealthPolicy.IsEmpty() {
		normalized.HealthPolicy = nil
	} else {
		normalized.HealthPolicy = o.HealthPolicy.Clone()
	}
	return normalized
}

func normalizeHeaders(headers []string) []string {
	normalized := slices.Collect(func(yield func(string) bool) {
		for _, h := range headers {
			if !yield(textproto.CanonicalMIMEHeaderKey(strings.TrimSpace(h))) {
				return
			}
		}
	})
	if normalized == nil {
		return []string{}
	}
	return normalized
}

func setOptions(options map[string]string) map[string]string {
	if options == nil {
		return nil
	}
	return maps.Collect(func(yield func(string, string) bool) {
		for key, value := range options {
			if value != "" && !yield(key, value) {
				return
			}
		}
	})
}

func DefaultVendor(kind connectors.Kind, vendorID *string) *string {
	switch {
	case !vendorMissing(vendorID):
		return vendorID
	case kind == connectors.KindPlugin:
		return nil
	default:
		return new(vendors.DefaultFor(string(kind)))
	}
}

func vendorMissing(vendorID *string) bool { return vendorID == nil || *vendorID == "" }

func (c Configuration) PluginDigest() string {
	if c.Kind != connectors.KindPlugin {
		return ""
	}
	return c.ProfileRevision
}

func (c Configuration) CredentialRequired() bool { return connectors.SecretRequired(c.AuthMode) }

func (c Configuration) Grant() bool { return c.AuthMode == connectors.AuthGrant }

func (c Configuration) Authenticates(pluginDigest, profileID string) bool {
	if c.Grant() {
		return profileID != "" && pluginDigest != "" && pluginDigest == c.ProfileRevision && profileID == c.ProfileID
	}
	return pluginDigest == "" && profileID == ""
}

func (c Configuration) Fingerprint() string {
	parts := []any{
		c.ProfileID, c.ProfileRevision, c.Kind, c.AuthMode, c.Endpoint, c.CloudRegion, c.CloudProject,
		c.BatchStorage, c.Deployment, c.APIVersion, c.Options.TuningDatasetURIPrefixes,
		c.Options.DocumentURIPrefixes, c.Options.Network, c.Options.SemanticHeaders,
		c.Options.QuerySettings, c.Options.OperationDefaults, c.Options.Bindings,
		c.Options.CredentialHeaders, c.Options.Models, c.Options.VendorID, c.Options.PluginOptions,
	}
	encoded, _ := json.Marshal(parts)
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])[:fingerprintLength]
}

const fingerprintLength = 32

func (c Configuration) Serving() (routing.Configuration, error) {
	served := routing.Configuration{
		Identity: c.Identity.StringIdentity(),
		Options: routing.ConfigurationOptions{
			Options:           c.Options.StringOptions(),
			Limits:            c.Options.Limits,
			Commitment:        c.Options.Commitment,
			HealthProbe:       c.Options.HealthProbe,
			HealthPolicy:      c.Options.HealthPolicy,
			SharedTokenQuotas: c.Options.SharedTokenQuotas,
		},
	}
	return served.Clone(), nil
}

func FromProvider(p routing.Provider) Configuration {
	return Configuration{
		Identity: p.Identity.PointerIdentity(),
		Options: Options{
			Options:           p.Options.PointerOptions(),
			Limits:            p.Limits,
			Commitment:        p.Commitment,
			HealthProbe:       p.HealthProbe,
			HealthPolicy:      p.HealthPolicy,
			SharedTokenQuotas: p.SharedTokenQuotas,
		},
	}
}

func (c Configuration) WithNetworkCredential(credentialID string) Configuration {
	if c.Options.Network == nil {
		return c
	}
	network := *c.Options.Network
	network.CredentialID = credentialID
	configured := c
	configured.Options.Network = &network
	return configured
}

func (c Configuration) connector(plugin *connectors.PluginProfile) connectors.Config {
	return c.Identity.Connector(c.Options.Options, plugin, "", "")
}
