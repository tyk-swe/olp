package vendors

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"
)

type Contract struct {
	ID, Name, Maintainer string
	Description          string
	Connector            string
	KindDefault          bool
	Endpoint             string
	Documentation        Link
	Discovery            bool
	Operations           []string
	Dialects             []string
	Parameters           []string
	Unsupported          []string
	Requests             map[string]RequestShape
	OperationEndpoints   map[string]string
	ProbeOperation       string
	Credential           *Credential
	Headers              map[string]string
	MediaWires           map[string]string
	ErrorClasses         []ErrorClass
	ErrorFormat          ErrorFormat
	AccountProbe         string
	BatchWindow          *BatchWindow
	BatchEndpoints       []string
	BatchAPI             string
	BatchDocumentation   string
	BatchOperations      []string
	BatchRefusal         string
	Preset               *Preset
}

type BatchWindow struct{ MinHours, MaxHours int }

func BatchWindowFor(vendor string) (BatchWindow, bool) {
	i, ok := index[vendor]
	if !ok || contracts[i].BatchWindow == nil {
		return BatchWindow{MinHours: 24, MaxHours: 24}, false
	}
	return *contracts[i].BatchWindow, true
}

func BatchEndpointsFor(vendor string) []string {
	i, ok := index[vendor]
	if !ok {
		return nil
	}
	return slices.Clone(contracts[i].BatchEndpoints)
}

func BatchAPIFor(vendor string) (string, bool) {
	i, ok := index[vendor]
	if !ok || contracts[i].BatchAPI == "" {
		return "", false
	}
	return contracts[i].BatchAPI, true
}

func BatchRefusalFor(vendor string) (string, bool) {
	i, ok := index[vendor]
	if !ok || contracts[i].BatchRefusal == "" {
		return "", false
	}
	return contracts[i].BatchRefusal, true
}

type ErrorClass struct {
	Status      int
	Type, Class string
}

func ErrorClassesFor(vendor string) []ErrorClass {
	i, ok := index[vendor]
	if !ok {
		return nil
	}
	return slices.Clone(contracts[i].ErrorClasses)
}

type ErrorFormat string

const (
	ErrorFormatOpenAI    ErrorFormat = ""
	ErrorFormatAWSSmithy ErrorFormat = "aws_smithy"
	ErrorFormatCohere    ErrorFormat = "cohere"
	ErrorFormatMistral   ErrorFormat = "mistral"
	ErrorFormatVoyage    ErrorFormat = "voyage"
)

func ErrorFormatFor(vendor string) ErrorFormat {
	i, ok := index[vendor]
	if !ok {
		return ErrorFormatOpenAI
	}
	return contracts[i].ErrorFormat
}

type Credential struct{ Header, Scheme string }

type Link struct{ Label, URL string }

type Preset struct {
	AuthMode    string
	Placeholder bool
	Profile     *ProfileRef
}

type ProfileRef struct{ ID, Revision string }

type RequestShape struct {
	Unsupported []string
	Drop        []string
	Rewrites    []Rewrite
	TextInput   bool
}

type Rewrite struct {
	From, To string
	Value    json.RawMessage
}

func (c Contract) Serves(operation string) bool { return slices.Contains(c.Operations, operation) }

func MediaOperations() []string { return slices.Clone(mediaOperations) }

func IsMediaOperation(op string) bool { return slices.Contains(mediaOperations, op) }

func MediaWire(vendor, operation string) string {
	i, ok := index[vendor]
	if !ok {
		return ""
	}
	return contracts[i].MediaWires[operation]
}

func HeadersFor(vendor string) map[string]string {
	i, ok := index[vendor]
	if !ok {
		return nil
	}
	return maps.Clone(contracts[i].Headers)
}

func CredentialFor(vendor string) (Credential, bool) {
	i, ok := index[vendor]
	if !ok || contracts[i].Credential == nil {
		return Credential{}, false
	}
	return *contracts[i].Credential, true
}

func (c Contract) Speaks(dialect string) bool { return slices.Contains(c.Dialects, dialect) }

func (c Contract) Request(operation string) RequestShape {
	shape := c.Requests[operation]
	shape.Unsupported = append(slices.Clone(c.Unsupported), shape.Unsupported...)
	return shape
}

// Shape returns a shared precomputed RequestShape for hot request paths;
// callers must not mutate it.
func Shape(vendor, operation string) (name string, shape RequestShape, reviewed bool) {
	i, ok := index[vendor]
	if !ok {
		return "", RequestShape{}, false
	}
	if shape, ok := shapes[i][operation]; ok {
		return contracts[i].Name, shape, true
	}
	return contracts[i].Name, RequestShape{Unsupported: contracts[i].Unsupported}, true
}

func All() []Contract {
	out := make([]Contract, len(contracts))
	for i, c := range contracts {
		out[i] = c.clone()
	}
	return out
}

func Lookup(id string) (Contract, bool) {
	if i, ok := index[id]; ok {
		return contracts[i].clone(), true
	}
	return Contract{}, false
}

func Serves(vendor, operation string) bool {
	i, ok := index[vendor]
	return !ok || contracts[i].Serves(operation)
}

func Speaks(vendor, dialect string) bool {
	i, ok := index[vendor]
	return !ok || contracts[i].Speaks(dialect)
}

func SoleSpeaker(dialect string) (string, bool) {
	vendor, ok := soleSpeakers[dialect]
	return vendor, ok
}

func DefaultFor(kind string) string {
	return cmp.Or(kindDefaults[kind], kind)
}

func Kind(vendor string) (string, bool) {
	i, ok := index[vendor]
	if !ok {
		return "", false
	}
	return contracts[i].Connector, true
}

func (c Contract) clone() Contract {
	c.Operations = slices.Clone(c.Operations)
	c.Dialects = slices.Clone(c.Dialects)
	c.Parameters = slices.Clone(c.Parameters)
	c.Unsupported = slices.Clone(c.Unsupported)
	c.OperationEndpoints = maps.Clone(c.OperationEndpoints)
	c.Headers = maps.Clone(c.Headers)
	c.MediaWires = maps.Clone(c.MediaWires)
	c.ErrorClasses = slices.Clone(c.ErrorClasses)
	c.BatchEndpoints = slices.Clone(c.BatchEndpoints)
	c.BatchOperations = slices.Clone(c.BatchOperations)
	if c.Credential != nil {
		cred := *c.Credential
		c.Credential = &cred
	}
	if c.BatchWindow != nil {
		window := *c.BatchWindow
		c.BatchWindow = &window
	}
	if c.Requests != nil {
		requests := make(map[string]RequestShape, len(c.Requests))
		for operation, shape := range c.Requests {
			shape.Unsupported = slices.Clone(shape.Unsupported)
			shape.Drop = slices.Clone(shape.Drop)
			if shape.Rewrites != nil {
				rewrites := make([]Rewrite, len(shape.Rewrites))
				for i, rw := range shape.Rewrites {
					rw.Value = slices.Clone(rw.Value)
					rewrites[i] = rw
				}
				shape.Rewrites = rewrites
			}
			requests[operation] = shape
		}
		c.Requests = requests
	}
	if c.Preset != nil {
		preset := *c.Preset
		if preset.Profile != nil {
			profile := *preset.Profile
			preset.Profile = &profile
		}
		c.Preset = &preset
	}
	return c
}

type ReasoningHistory uint8

const (
	NoReasoningHistory ReasoningHistory = iota
	ReasoningContent
	ReasoningDetails
	EncryptedReasoning
)

func ChatReasoning(vendor string) ReasoningHistory {
	switch vendor {
	case "deepseek", "moonshot", "moonshot-cn", "zai", "zhipu", "kimi_code", "zai_coding", "minimax", "minimax-cn", "minimax_plan":
		return ReasoningContent
	case "openrouter":
		return ReasoningDetails
	case "dashscope", "dashscope-cn", "qwen_token_plan":
		return EncryptedReasoning
	}
	return NoReasoningHistory
}
