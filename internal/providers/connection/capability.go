package connection

import (
	"fmt"
	"slices"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/operations/registry"
	"github.com/tyk-swe/olp/internal/routing"
)

type Capability connectors.Capability

const maxCapabilities = 64

var vocabulary = capabilityVocabulary()

func capabilityVocabulary() []Capability {
	canonical := connectors.CapabilityVocabulary()
	vocabulary := make([]Capability, len(canonical))
	for i, capability := range canonical {
		vocabulary[i] = Capability(capability)
	}
	return vocabulary
}

func Vocabulary() []Capability { return slices.Clone(vocabulary) }

func (c Capability) available() bool {
	return slices.Contains(vocabulary, c) || registry.Catalog().Supports(c.Operation, c.Surface, c.Mode)
}

func ValidCapabilities(declared []Capability) ([]Capability, error) {
	if len(declared) > maxCapabilities {
		return nil, &routing.ValidationError{Field: "capabilities", Message: fmt.Sprintf("Declare at most %d capabilities per model.", maxCapabilities)}
	}
	if i := slices.IndexFunc(declared, func(c Capability) bool { return !c.available() }); i >= 0 {
		c := declared[i]
		return nil, &routing.Refusal{Code: "capability_unavailable", Message: fmt.Sprintf("The %s/%s/%s capability is not available in this release.", c.Operation, c.Surface, c.Mode)}
	}
	var unique []Capability
	for i, c := range declared {
		if !slices.Contains(declared[:i], c) {
			unique = append(unique, c)
		}
	}
	return unique, nil
}
