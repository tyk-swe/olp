package prompts

import (
	"fmt"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/ids"
)

const (
	MaxPartialDepth     = 3
	MaxArrayItems       = 64
	MaxEnumOptions      = 64
	MaxDescriptionBytes = 1024
	MaxSectionDepth     = 8
)

// PartialRef identifies a prompt publication partial referenced via
// {{> publication_id@revision_id}} or {{> publication_id@label}}.
type PartialRef struct {
	PublicationID string
	RevisionID    string
	Label         string
}

func (r PartialRef) String() string {
	if r.RevisionID != "" {
		return r.PublicationID + "@" + r.RevisionID
	}
	return r.PublicationID + "@" + r.Label
}

// PartialResolver resolves a prompt partial in memory during rendering.
type PartialResolver func(ref PartialRef) (*Definition, error)

// ParsePartialRef parses "publication_id@revision_id" or "publication_id@label".
func ParsePartialRef(raw string) (PartialRef, error) {
	trimmed := strings.TrimSpace(raw)
	pubID, target, ok := strings.Cut(trimmed, "@")
	if !ok || strings.Contains(target, "@") {
		return PartialRef{}, fmt.Errorf("%w: invalid partial reference %q", ErrTemplate, raw)
	}
	pubID = strings.TrimSpace(pubID)
	target = strings.TrimSpace(target)
	if !ids.Valid(pubID) {
		return PartialRef{}, fmt.Errorf("%w: invalid partial publication id %q", ErrTemplate, pubID)
	}
	if target == "production" || target == "staging" {
		return PartialRef{PublicationID: pubID, Label: target}, nil
	}
	if ids.Valid(target) {
		return PartialRef{PublicationID: pubID, RevisionID: target}, nil
	}
	return PartialRef{}, fmt.Errorf("%w: invalid partial target %q", ErrTemplate, target)
}

type nodeKind uint8

const (
	nodeText nodeKind = iota
	nodeVar
	nodeSection
	nodeInverted
	nodePartial
)

type templateNode struct {
	kind     nodeKind
	text     string
	name     string
	raw      string
	partial  PartialRef
	children []templateNode
}

type sectionFrame struct {
	kind     nodeKind
	name     string
	children []templateNode
}

func parseTemplate(template string) ([]templateNode, error) {
	var root []templateNode
	var stack []sectionFrame

	appendNode := func(n templateNode) {
		if len(stack) == 0 {
			root = append(root, n)
			return
		}
		top := &stack[len(stack)-1]
		top.children = append(top.children, n)
	}

	for i := 0; i < len(template); {
		rel := strings.Index(template[i:], "{{")
		if rel < 0 {
			appendNode(templateNode{kind: nodeText, text: template[i:]})
			break
		}
		if rel > 0 {
			appendNode(templateNode{kind: nodeText, text: template[i : i+rel]})
		}
		start := i + rel
		if start+2 < len(template) && template[start+2] == '{' {
			appendNode(templateNode{kind: nodeText, text: "{"})
			i = start + 1
			continue
		}
		closeRel := strings.Index(template[start+2:], "}}")
		if closeRel < 0 {
			appendNode(templateNode{kind: nodeText, text: template[start:]})
			break
		}
		closeEnd := start + 2 + closeRel + 2
		rawTag := template[start:closeEnd]
		inner := strings.TrimSpace(template[start+2 : start+2+closeRel])

		switch {
		case strings.HasPrefix(inner, ">"):
			ref, err := ParsePartialRef(inner[1:])
			if err != nil {
				return nil, err
			}
			appendNode(templateNode{kind: nodePartial, partial: ref, raw: rawTag})
			i = closeEnd

		case strings.HasPrefix(inner, "#") || strings.HasPrefix(inner, "^"):
			kind := nodeSection
			if inner[0] == '^' {
				kind = nodeInverted
			}
			name := strings.TrimSpace(inner[1:])
			if !namePattern.MatchString(name) {
				return nil, fmt.Errorf("%w: invalid section name %q", ErrTemplate, name)
			}
			if len(stack) >= MaxSectionDepth {
				return nil, fmt.Errorf("%w: section nesting exceeds maximum depth of %d", ErrTemplate, MaxSectionDepth)
			}
			stack = append(stack, sectionFrame{kind: kind, name: name})
			i = closeEnd

		case strings.HasPrefix(inner, "/"):
			name := strings.TrimSpace(inner[1:])
			if len(stack) == 0 || stack[len(stack)-1].name != name {
				return nil, fmt.Errorf("%w: unexpected closing section {{/%s}}", ErrTemplate, name)
			}
			completed := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			appendNode(templateNode{
				kind:     completed.kind,
				name:     completed.name,
				children: completed.children,
			})
			i = closeEnd

		case inner == ".":
			appendNode(templateNode{kind: nodeVar, name: ".", raw: rawTag})
			i = closeEnd

		case namePattern.MatchString(inner):
			appendNode(templateNode{kind: nodeVar, name: inner, raw: rawTag})
			i = closeEnd

		default:
			appendNode(templateNode{kind: nodeText, text: "{{"})
			i = start + 2
		}
	}

	if len(stack) > 0 {
		top := stack[len(stack)-1]
		sigil := "#"
		if top.kind == nodeInverted {
			sigil = "^"
		}
		return nil, fmt.Errorf("%w: unclosed section {{%s%s}}", ErrTemplate, sigil, top.name)
	}

	return root, nil
}

func validateNodes(nodes []templateNode, schema *VariableSchema, inLoop bool) error {
	for _, node := range nodes {
		switch node.kind {
		case nodeVar:
			if node.name == "." {
				if !inLoop {
					return fmt.Errorf("%w: {{.}} can only be used inside an array section", ErrTemplate)
				}
				continue
			}
			if _, ok := schema.Properties[node.name]; !ok && !schema.AdditionalProperties {
				return fmt.Errorf("%w: undeclared variable %q", ErrTemplate, node.name)
			}
		case nodeSection:
			prop, ok := schema.Properties[node.name]
			if !ok && !schema.AdditionalProperties {
				return fmt.Errorf("%w: undeclared variable %q", ErrTemplate, node.name)
			}
			childLoop := inLoop || (ok && prop.Type == "array")
			if err := validateNodes(node.children, schema, childLoop); err != nil {
				return err
			}
		case nodeInverted:
			if _, ok := schema.Properties[node.name]; !ok && !schema.AdditionalProperties {
				return fmt.Errorf("%w: undeclared variable %q", ErrTemplate, node.name)
			}
			if err := validateNodes(node.children, schema, inLoop); err != nil {
				return err
			}
		}
	}
	return nil
}

// ExtractPartialRefs parses all messages and returns unique partial references in order.
func ExtractPartialRefs(messages []Message) ([]PartialRef, error) {
	seen := make(map[PartialRef]bool)
	var refs []PartialRef
	var walk func(nodes []templateNode)
	walk = func(nodes []templateNode) {
		for _, node := range nodes {
			switch node.kind {
			case nodePartial:
				if !seen[node.partial] {
					seen[node.partial] = true
					refs = append(refs, node.partial)
				}
			case nodeSection, nodeInverted:
				walk(node.children)
			}
		}
	}
	for _, msg := range messages {
		nodes, err := parseTemplate(msg.Content)
		if err != nil {
			return nil, err
		}
		walk(nodes)
	}
	return refs, nil
}

type renderedValue struct {
	present bool
	kind    string
	text    string
	truthy  bool
	items   []string
}

type renderContext struct {
	remaining *int64
	resolver  PartialResolver
	depth     int
	active    map[string]bool
}

func (rc *renderContext) write(out *strings.Builder, segment string) error {
	if int64(len(segment)) > *rc.remaining {
		return ErrRenderTooLarge
	}
	*rc.remaining -= int64(len(segment))
	out.WriteString(segment)
	return nil
}

func (rc *renderContext) renderNodes(out *strings.Builder, nodes []templateNode, vars map[string]renderedValue, loopItem *string) error {
	for _, node := range nodes {
		switch node.kind {
		case nodeText:
			if err := rc.write(out, node.text); err != nil {
				return err
			}
		case nodeVar:
			if node.name == "." {
				if loopItem != nil {
					if err := rc.write(out, *loopItem); err != nil {
						return err
					}
				}
				continue
			}
			val, ok := vars[node.name]
			if !ok {
				if err := rc.write(out, node.raw); err != nil {
					return err
				}
				continue
			}
			if err := rc.write(out, val.text); err != nil {
				return err
			}
		case nodeSection:
			val, ok := vars[node.name]
			if !ok || !val.truthy {
				continue
			}
			if val.kind == "array" {
				for _, item := range val.items {
					current := item
					if err := rc.renderNodes(out, node.children, vars, &current); err != nil {
						return err
					}
				}
				continue
			}
			if err := rc.renderNodes(out, node.children, vars, loopItem); err != nil {
				return err
			}
		case nodeInverted:
			val, ok := vars[node.name]
			if ok && val.truthy {
				continue
			}
			if err := rc.renderNodes(out, node.children, vars, loopItem); err != nil {
				return err
			}
		case nodePartial:
			if err := rc.renderPartial(out, node.partial, vars); err != nil {
				return err
			}
		}
	}
	return nil
}

func (rc *renderContext) renderPartial(out *strings.Builder, ref PartialRef, parentVars map[string]renderedValue) error {
	if rc.resolver == nil {
		return fmt.Errorf("%w: partial %s cannot be resolved", ErrTemplate, ref.String())
	}
	if rc.depth >= MaxPartialDepth {
		return fmt.Errorf("%w: partial include depth exceeds maximum of %d", ErrTemplate, MaxPartialDepth)
	}
	if rc.active[ref.PublicationID] {
		return fmt.Errorf("%w: circular partial reference %q", ErrTemplate, ref.PublicationID)
	}
	def, err := rc.resolver(ref)
	if err != nil || def == nil {
		return fmt.Errorf("%w: partial %s was not found", ErrTemplate, ref.String())
	}
	if err := def.Validate(); err != nil {
		return err
	}
	childVars, err := resolvePartialValues(def.VariableSchema, parentVars)
	if err != nil {
		return err
	}
	rc.active[ref.PublicationID] = true
	defer delete(rc.active, ref.PublicationID)

	childCtx := &renderContext{
		remaining: rc.remaining,
		resolver:  rc.resolver,
		depth:     rc.depth + 1,
		active:    rc.active,
	}
	for i, msg := range def.Messages {
		if i > 0 {
			if err := childCtx.write(out, "\n\n"); err != nil {
				return err
			}
		}
		nodes, err := parseTemplate(msg.Content)
		if err != nil {
			return err
		}
		if err := childCtx.renderNodes(out, nodes, childVars, nil); err != nil {
			return err
		}
	}
	return nil
}
