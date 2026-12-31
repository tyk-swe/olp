package upstream

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/oif/canonical"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/routing"
)

var (
	ErrCertification  = errors.New("upstream MCP certification failed")
	ErrCatalogDrifted = errors.New("upstream MCP catalog digest drifted")
	toolName          = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
)

type Catalog struct {
	Protocol string            `json:"protocol_version"`
	Tools    []routing.MCPTool `json:"tools"`
	Digest   string            `json:"digest"`
}

func CertifyOptions(ctx context.Context, policy *egress.Policy, endpoint string, credential []byte, opts TransportOptions) (*Catalog, error) {
	certifyContext, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	c, err := dialTransport(certifyContext, policy, endpoint, credential, opts.Executables, TransportOptions{ClientName: "openllmproxy-certifier", Timeout: 10 * time.Second, Transport: opts.Transport, Stdio: opts.Stdio, OpenAPI: opts.OpenAPI, CompiledOpenAPI: opts.CompiledOpenAPI})
	if err != nil {
		return nil, ErrCertification
	}
	defer c.Close(certifyContext)
	return CertifyCatalog(certifyContext, c, credential)
}

func CertifyCatalog(ctx context.Context, upstream Upstream, credential []byte) (*Catalog, error) {
	token := string(credential)
	result := &Catalog{Protocol: upstream.Protocol(), Tools: []routing.MCPTool{}}
	seen := map[string]bool{}
	cursors := map[string]bool{}
	cursor := ""
	for range 16 {
		listing, listErr := upstream.ListTools(ctx, cursor)
		if listErr != nil || listing.Tools == nil {
			return nil, ErrCertification
		}
		for _, t := range listing.Tools {
			if !toolName.MatchString(t.Name) || seen[t.Name] || len(t.Description) > 4096 || len(t.InputSchema) > 64<<10 || len(result.Tools) >= 128 {
				return nil, ErrCertification
			}
			// Static authentication is never retained in upstream descriptions or
			// schema defaults, even when a hostile server reflects its bearer value.
			if token != "" && (strings.Contains(t.Name, token) || strings.Contains(t.Description, token) || bytes.Contains(t.InputSchema, credential)) {
				return nil, ErrCertification
			}
			doc, err := routing.ParseToolSchema(t.InputSchema)
			if err != nil {
				return nil, ErrCertification
			}
			if token != "" && reflectsCredentialValue(doc.Root(), token) {
				return nil, ErrCertification
			}
			if err := routing.ValidateToolSchemaDocument(doc); err != nil {
				return nil, ErrCertification
			}
			input := canonical.Encode(doc.Root())
			seen[t.Name] = true
			result.Tools = append(result.Tools, routing.MCPTool{Name: t.Name, Description: t.Description, InputSchema: input})
		}
		if listing.NextCursor == "" {
			digest, err := computeCatalogDigest(upstream, result.Tools)
			if err != nil {
				return nil, ErrCertification
			}
			result.Digest = digest
			return result, nil
		}
		if len(listing.NextCursor) > 1024 || cursors[listing.NextCursor] {
			return nil, ErrCertification
		}
		cursors[listing.NextCursor] = true
		cursor = listing.NextCursor
	}
	return nil, ErrCertification
}

// VerifyCatalogDigest verifies that an upstream catalog matches pinnedDigest
// without recompiling JSON Schemas on the matching hot path. On a digest
// mismatch it runs full schema validation to distinguish ErrCertification from
// ErrCatalogDrifted.
func VerifyCatalogDigest(ctx context.Context, upstream Upstream, credential []byte, pinnedDigest string) error {
	token := string(credential)
	if rest, ok := upstream.(*openAPITransport); ok {
		digest, docs, err := rest.binding.CatalogDigest(rest.endpoint)
		if err != nil {
			return ErrCertification
		}
		if token != "" {
			i := 0
			for op := range rest.binding.Operations() {
				if strings.Contains(op.ToolName(), token) || strings.Contains(op.Description(), token) || op.InputSchemaContains(credential) || reflectsCredentialValue(docs[i].Root(), token) {
					return ErrCertification
				}
				i++
			}
		}
		if digest != pinnedDigest {
			return ErrCatalogDrifted
		}
		return nil
	}

	var parser oif.Parser
	tools := make([]routing.MCPTool, 0, 16)
	seen := make(map[string]bool, 16)
	var cursors map[string]bool
	cursor := ""
	for range 16 {
		listing, listErr := upstream.ListTools(ctx, cursor)
		if listErr != nil || listing.Tools == nil {
			return ErrCertification
		}
		for _, t := range listing.Tools {
			if !toolName.MatchString(t.Name) || seen[t.Name] || len(t.Description) > 4096 || len(t.InputSchema) > 64<<10 || len(tools) >= 128 {
				return ErrCertification
			}
			if token != "" && (strings.Contains(t.Name, token) || strings.Contains(t.Description, token) || bytes.Contains(t.InputSchema, credential)) {
				return ErrCertification
			}
			doc, err := routing.ParseToolSchemaWith(&parser, t.InputSchema)
			if err != nil {
				return ErrCertification
			}
			if token != "" && reflectsCredentialValue(doc.Root(), token) {
				return ErrCertification
			}
			input := canonical.Encode(doc.Root())
			seen[t.Name] = true
			tools = append(tools, routing.MCPTool{Name: t.Name, Description: t.Description, InputSchema: input})
		}
		if listing.NextCursor == "" {
			digest, err := computeCatalogDigest(upstream, tools)
			if err != nil {
				return ErrCertification
			}
			if digest == pinnedDigest {
				return nil
			}
			for _, tool := range tools {
				if err := validateSchema(tool.InputSchema); err != nil {
					return ErrCertification
				}
			}
			return ErrCatalogDrifted
		}
		if len(listing.NextCursor) > 1024 || cursors[listing.NextCursor] {
			return ErrCertification
		}
		if cursors == nil {
			cursors = map[string]bool{}
		}
		cursors[listing.NextCursor] = true
		cursor = listing.NextCursor
	}
	return ErrCertification
}

func computeCatalogDigest(upstream Upstream, tools []routing.MCPTool) (string, error) {
	slices.SortFunc(tools, func(a, b routing.MCPTool) int { return cmp.Compare(a.Name, b.Name) })
	encoded, err := json.Marshal(tools)
	if err != nil || len(encoded) > 1<<20 {
		return "", ErrCertification
	}
	// Bind the reviewed REST dispatch mapping as well as the MCP schemas.
	// PostgreSQL may reorder schema JSON, so use the canonical encoding
	// above and exclude raw schema bytes from the mapping.
	if rest, ok := upstream.(*openAPITransport); ok {
		ops := make([]routing.MCPOpenAPIOperation, 0, rest.binding.OperationCount())
		for op := range rest.binding.Operations() {
			ops = append(ops, op.MappingOperation())
		}
		mapping, err := json.Marshal(ops)
		if err != nil {
			return "", ErrCertification
		}
		encoded = append(encoded, '\n')
		encoded = append(encoded, rest.endpoint...)
		encoded = append(encoded, '\n')
		encoded = append(encoded, mapping...)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

func validateSchema(raw json.RawMessage) error {
	if err := routing.ValidateToolSchema(raw); err != nil {
		return ErrCertification
	}
	return nil
}

func reflectsCredentialValue(v oif.Value, credential string) bool {
	switch v.Kind() {
	case oif.String:
		s, ok := v.Chars()
		return ok && strings.Contains(s, credential)
	case oif.Array:
		for i := range v.Len() {
			if reflectsCredentialValue(v.Elem(i), credential) {
				return true
			}
		}
	case oif.Object:
		for i := range v.Len() {
			m := v.MemberAt(i)
			if strings.Contains(m.Name, credential) || reflectsCredentialValue(m.Value, credential) {
				return true
			}
		}
	}
	return false
}

func reflectsCredential(value any, credential string) bool {
	switch v := value.(type) {
	case string:
		return strings.Contains(v, credential)
	case []any:
		for _, item := range v {
			if reflectsCredential(item, credential) {
				return true
			}
		}
	case map[string]any:
		for key, item := range v {
			if strings.Contains(key, credential) || reflectsCredential(item, credential) {
				return true
			}
		}
	}
	return false
}
