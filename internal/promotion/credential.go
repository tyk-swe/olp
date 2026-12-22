package promotion

import (
	"encoding/json"
	"maps"
	"slices"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/platform/secrets/store"
)

const MaxSecret = 64 << 10

type Vault struct {
	Keys         *secrets.KeyRing
	Installation string
}

type Ref string

type Credential = secrets.Credential
type Sealed = secrets.Sealed
type External = secrets.External

type Bindings map[Ref]Credential

type Claim struct {
	Ref    Ref
	Accept func(Credential) error
}

func ParseBindings(request contract.ConfigurationPromotionRequest) (Bindings, error) {
	sealed := ptr.Value(request.SecretBindings)
	external := ptr.Value(request.ExternalCredentialBindings)
	bindings := make(Bindings, len(sealed)+len(external))
	for ref, secret := range sealed {
		bindings[Ref(ref)] = Sealed{Secret: secret}
	}
	for ref, reference := range external {
		if _, conflict := sealed[ref]; conflict {
			return nil, problem.Invalid("external_credential_bindings", "A reference cannot also have a plaintext binding.")
		}
		bindings[Ref(ref)] = External{Reference: storeReference(reference)}
	}
	return bindings, nil
}

func BearerClaims(refs []Ref) []Claim {
	return Map(refs, func(ref Ref) Claim { return Claim{Ref: ref, Accept: AcceptBearer} })
}

func (b Bindings) HasExternal() bool {
	for _, credential := range b {
		if _, external := credential.(External); external {
			return true
		}
	}
	return false
}

func Claimed(bindings Bindings, claims []Claim) error {
	if len(bindings) == 0 {
		return nil
	}
	byRef := make(map[Ref][]func(Credential) error, len(bindings))
	for _, claim := range claims {
		if _, bound := bindings[claim.Ref]; bound {
			byRef[claim.Ref] = append(byRef[claim.Ref], claim.Accept)
		}
	}
	for _, ref := range slices.Sorted(maps.Keys(bindings)) {
		credential := bindings[ref]
		checks := byRef[ref]
		if len(checks) == 0 {
			if _, external := credential.(External); external {
				return externalRefused()
			}
			continue
		}
		for _, check := range checks {
			if err := check(credential); err != nil {
				return err
			}
		}
	}
	return nil
}

func externalRefused() error {
	return problem.Invalid("external_credential_bindings", "Use a document reference and a valid external secret reference.")
}

func ValidateExternal(reference store.Reference) error {
	if reference.Validate() != nil {
		return externalRefused()
	}
	return nil
}

func AcceptBearer(credential Credential) error {
	return SealedOnly("Static bearer material uses sealed bindings.", func(secret string) error {
		encoded, err := json.Marshal(secret)
		if err != nil {
			return err
		}
		if _, err := secrets.ParseBearer(encoded); err != nil {
			return problem.Invalid("credential", err.Error())
		}
		return nil
	})(credential)
}

func SealedOnly(refusal string, validate func(secret string) error) func(Credential) error {
	return func(credential Credential) error {
		sealed, ok := credential.(Sealed)
		if !ok {
			return problem.Invalid("external_credential_bindings", refusal)
		}
		return validate(sealed.Secret)
	}
}

func storeReference(reference contract.ExternalCredentialReference) store.Reference {
	return store.Reference{
		Store:    string(reference.Store),
		SecretID: reference.SecretId,
		Version:  reference.Version,
		Region:   ptr.Value(reference.Region),
		Field:    ptr.Value(reference.Field),
	}
}
