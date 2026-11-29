// Package management provides contract-generated operations and a bounded HTTP
// client for OLP's management API. The server remains the authority for scopes,
// project access, validation, ETags and mutation audit.
package management

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sync"
)

//go:embed operations.gen.json
var registry []byte

type Parameter struct {
	Name     string `json:"name"`
	In       string `json:"in"`
	Required bool   `json:"required"`
	Type     string `json:"type"`
}

// Operation is generated from management/management.json by make api.
type Operation struct {
	Name            string            `json:"name"`
	Group           string            `json:"group"`
	Method          string            `json:"method"`
	ReadOnly        bool              `json:"read_only"`
	Path            string            `json:"path"`
	Description     string            `json:"description"`
	Scopes          [][]string        `json:"scopes"`
	Parameters      []Parameter       `json:"parameters"`
	BodyRequired    bool              `json:"body_required"`
	InputSchema     json.RawMessage   `json:"input_schema"`
	ResponseHeaders map[string]string `json:"response_headers"`
}

type parsedRegistry struct {
	operations []Operation
	byName     map[string]Operation
}

type operationRegistry struct {
	once   sync.Once
	parse  func() parsedRegistry
	parsed parsedRegistry
}

var cachedRegistry = operationRegistry{
	parse: func() parsedRegistry {
		return parseRegistry(registry)
	},
}

func parseRegistry(raw []byte) parsedRegistry {
	var operations []Operation
	if err := json.Unmarshal(raw, &operations); err != nil {
		panic(fmt.Sprintf("generated management registry: %v", err))
	}
	byName := make(map[string]Operation, len(operations))
	for _, operation := range operations {
		if _, exists := byName[operation.Name]; !exists {
			byName[operation.Name] = operation
		}
	}
	return parsedRegistry{operations: operations, byName: byName}
}

func cloneOperation(op Operation) Operation {
	var scopes [][]string
	if op.Scopes != nil {
		scopes = make([][]string, len(op.Scopes))
		for i, group := range op.Scopes {
			scopes[i] = slices.Clone(group)
		}
	}
	return Operation{
		Name:            op.Name,
		Group:           op.Group,
		Method:          op.Method,
		ReadOnly:        op.ReadOnly,
		Path:            op.Path,
		Description:     op.Description,
		Scopes:          scopes,
		Parameters:      slices.Clone(op.Parameters),
		BodyRequired:    op.BodyRequired,
		InputSchema:     slices.Clone(op.InputSchema),
		ResponseHeaders: maps.Clone(op.ResponseHeaders),
	}
}

func (r *operationRegistry) load() parsedRegistry {
	r.once.Do(func() {
		r.parsed = r.parse()
	})
	return r.parsed
}

func (r *operationRegistry) operations() []Operation {
	cached := r.load().operations
	cloned := make([]Operation, len(cached))
	for i, op := range cached {
		cloned[i] = cloneOperation(op)
	}
	return cloned
}

func (r *operationRegistry) lookup(name string) (Operation, bool) {
	op, ok := r.load().byName[name]
	if !ok {
		return Operation{}, false
	}
	return cloneOperation(op), true
}

// Operations returns an independent registry so callers cannot change other
// clients' contract metadata.
func Operations() []Operation {
	return cachedRegistry.operations()
}

// Lookup finds a management-token operation by its contract operationId.
func Lookup(name string) (Operation, bool) {
	return cachedRegistry.lookup(name)
}

// ResponseMetadata returns only the safe response facts declared by this
// operation's contract. Parent ETags describe the committed atomic transition,
// including replay, rather than a later read of mutable parent state.
func (operation Operation) ResponseMetadata(header http.Header) map[string]string {
	metadata := map[string]string{}
	for name, field := range operation.ResponseHeaders {
		if value := header.Get(name); value != "" {
			metadata[field] = value
		}
	}
	return metadata
}
