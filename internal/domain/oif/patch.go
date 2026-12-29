package oif

import (
	"encoding/json"
	"errors"
	"iter"
	"slices"
	"strconv"
	"strings"
)

type parsedChange struct {
	change Change
	doc    Document
}

type patcher struct {
	limits   Limits
	byPath   map[string]parsedChange
	paths    []string
	sortRoot bool
	raw      strings.Builder
	nodes    []node
	members  []member
	elements []int32
}

// ApplySorted is Apply with top-level root object keys emitted in sorted order.
func ApplySorted(source Document, changes []Change) (Document, error) {
	return applyChangesMode(source, changes, true)
}

func applyChanges(source Document, changes []Change) (Document, error) {
	return applyChangesMode(source, changes, false)
}

func applyChangesMode(source Document, changes []Change, sortRoot bool) (Document, error) {
	if !source.Valid() {
		return Document{}, errors.New("missing source")
	}
	if len(changes) == 0 && !sortRoot {
		return source, nil
	}
	var byPath map[string]parsedChange
	var paths []string
	var extraBytes, extraNodes int
	if len(changes) > 0 {
		var err error
		byPath, paths, extraBytes, extraNodes, err = indexParsedChanges(source, changes)
		if err != nil {
			return Document{}, err
		}
		if root, ok := byPath[""]; ok {
			if sortRoot && root.doc.Root().Kind() == Object {
				return applyChangesMode(root.doc, nil, true)
			}
			return root.doc, nil
		}
	}
	limits := source.Limits()
	p := &patcher{
		limits:   limits,
		byPath:   byPath,
		paths:    paths,
		sortRoot: sortRoot,
		nodes:    make([]node, 0, min(limits.MaxNodes, len(source.data.nodes)+extraNodes)),
		members:  make([]member, 0, len(source.data.members)+len(changes)),
		elements: make([]int32, 0, len(source.data.elements)),
	}
	p.raw.Grow(min(limits.MaxBytes, len(source.data.raw)+extraBytes+len(changes)*16))
	if _, err := p.patch(source.Root(), "", 0); err != nil {
		return Document{}, err
	}
	if p.raw.Len() > limits.MaxBytes {
		return Document{}, &SourceError{Code: "byte_limit"}
	}
	d := &document{
		raw:      p.raw.String(),
		nodes:    p.nodes,
		members:  p.members,
		elements: p.elements,
		limits:   limits,
	}
	return Document{d}, nil
}

func indexParsedChanges(source Document, changes []Change) (map[string]parsedChange, []string, int, int, error) {
	limits := source.Limits()
	if len(changes) > limits.MaxNodes {
		return nil, nil, 0, 0, errors.New("overlay exceeds node limit")
	}
	replacementBytes := 0
	extraNodes := 0
	byPath := make(map[string]parsedChange, len(changes))
	for _, c := range changes {
		if len(c.Value) > limits.MaxBytes-replacementBytes {
			return nil, nil, 0, 0, errors.New("overlay exceeds byte limit")
		}
		replacementBytes += len(c.Value)
		if c.Origin == "" || c.Reason == "" {
			return nil, nil, 0, 0, errors.New("overlay requires provenance")
		}
		if _, ok := byPath[c.Pointer]; ok {
			return nil, nil, 0, 0, errors.New("duplicate overlay path")
		}
		if err := validateChangeTarget(source, c); err != nil {
			return nil, nil, 0, 0, err
		}
		var doc Document
		if !c.Remove {
			var err error
			doc, err = ParseJSONString(c.Value, limits)
			if err != nil {
				return nil, nil, 0, 0, err
			}
			extraNodes += len(doc.data.nodes)
		}
		byPath[c.Pointer] = parsedChange{change: c, doc: doc}
	}
	paths := make([]string, 0, len(byPath))
	for path := range byPath {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	for _, path := range paths {
		for i := strings.LastIndex(path, "/"); i >= 0; i = strings.LastIndex(path[:i], "/") {
			if _, ok := byPath[path[:i]]; ok {
				return nil, nil, 0, 0, errors.New("overlapping overlay paths")
			}
		}
	}
	return byPath, paths, replacementBytes, extraNodes, nil
}

func validateChangeTarget(source Document, c Change) error {
	if c.Pointer == "" {
		if c.Remove {
			return errors.New("cannot remove document")
		}
		return nil
	}
	i := strings.LastIndex(c.Pointer, "/")
	if i < 0 {
		return errors.New("invalid overlay pointer")
	}
	parent, ok := source.Lookup(c.Pointer[:i])
	if !ok {
		return errors.New("overlay parent does not exist")
	}
	_, exists := source.Lookup(c.Pointer)
	if parent.Kind() != Object && (parent.Kind() != Array || !exists || c.Remove) {
		return errors.New("overlay would change array structure")
	}
	if c.Remove && !exists {
		return errors.New("overlay removal does not exist")
	}
	if _, ok := unescapeSegment(c.Pointer[i+1:]); !ok {
		return errors.New("invalid JSON pointer escape")
	}
	return nil
}

func (p *patcher) reserve() (int, error) {
	if len(p.nodes) >= p.limits.MaxNodes {
		return 0, &SourceError{Code: "node_limit"}
	}
	index := len(p.nodes)
	p.nodes = append(p.nodes, node{})
	return index, nil
}

// childPaths yields the encoded segment and full pointer of each affected
// child. All changes under one parent are contiguous in the sorted paths.
func (p *patcher) childPaths(path string) iter.Seq2[string, string] {
	return func(yield func(string, string) bool) {
		prefix := path + "/"
		start, _ := slices.BinarySearch(p.paths, prefix)
		for _, candidate := range p.paths[start:] {
			rest, ok := strings.CutPrefix(candidate, prefix)
			if !ok {
				break
			}
			segment, _, _ := strings.Cut(rest, "/")
			if !yield(segment, candidate[:len(prefix)+len(segment)]) {
				return
			}
		}
	}
}

// Reserve the parent's contiguous range before visiting its children.
// Recursion may grow the backing array, so callers retain only the offset.
func reserveChildren[T any](dst *[]T, count int) int {
	start := len(*dst)
	*dst = slices.Grow(*dst, count)[:start+count]
	return start
}

func (p *patcher) patch(v Value, path string, depth int) (int, error) {
	// Below the root, an empty path marks an untouched child.
	if (depth > 0 && path == "") || (len(p.paths) == 0 && v.Kind() != Object) {
		n := v.data.nodes[v.index]
		base := p.raw.Len()
		p.raw.WriteString(v.data.raw[n.start:n.end])
		if p.raw.Len() > p.limits.MaxBytes {
			return 0, &SourceError{Code: "byte_limit"}
		}
		return p.copySubtree(v.data, v.index, base-int(n.start), depth)
	}
	if pc, ok := p.byPath[path]; ok {
		base := p.raw.Len()
		p.raw.WriteString(pc.doc.data.raw)
		if p.raw.Len() > p.limits.MaxBytes {
			return 0, &SourceError{Code: "byte_limit"}
		}
		return p.copySubtree(pc.doc.data, 0, base, depth)
	}
	if depth > p.limits.MaxDepth {
		return 0, &SourceError{Code: "depth_limit"}
	}
	if v.Kind() == Array {
		return p.patchArray(v, path, depth)
	}
	return p.patchObject(v, path, depth)
}

func (p *patcher) patchArray(v Value, path string, depth int) (int, error) {
	index, err := p.reserve()
	if err != nil {
		return 0, err
	}
	start := p.raw.Len()
	p.raw.WriteByte('[')
	src := v.data.nodes[v.index]
	srcElems := v.data.elements[src.childStart : src.childStart+src.childLen]
	touched := make(map[int]string)
	for segment, childPath := range p.childPaths(path) {
		if i, err := strconv.Atoi(segment); err == nil && strconv.Itoa(i) == segment {
			touched[i] = childPath
		}
	}
	elemStart := reserveChildren(&p.elements, len(srcElems))
	for i, childIdx := range srcElems {
		if i > 0 {
			p.raw.WriteByte(',')
		}
		next, err := p.patch(Value{v.data, int(childIdx)}, touched[i], depth+1)
		if err != nil {
			return 0, err
		}
		p.elements[elemStart+i] = int32(next)
	}
	p.raw.WriteByte(']')
	p.nodes[index] = node{start: int32(start), end: int32(p.raw.Len()), childStart: int32(elemStart), childLen: src.childLen, kind: Array}
	return index, nil
}

func (p *patcher) patchObject(v Value, path string, depth int) (int, error) {
	index, err := p.reserve()
	if err != nil {
		return 0, err
	}
	// Build the member list directly in the destination, keeping the source
	// offsets until each key and its value have been written.
	memStart := len(p.members)
	touched := make(map[string]string)
	p.objectMembers(v, path, touched)
	count := len(p.members) - memStart
	start := p.raw.Len()
	p.raw.WriteByte('{')
	for i := range count {
		if i > 0 {
			p.raw.WriteByte(',')
		}
		m := p.members[memStart+i]
		keyStart := p.raw.Len()
		var childValue Value
		if m.index >= 0 {
			p.raw.WriteString(v.data.raw[m.keyStart:m.keyEnd])
			childValue = Value{v.data, int(m.index)}
		} else {
			appendJSONKey(&p.raw, m.name)
		}
		keyEnd := p.raw.Len()
		p.raw.WriteByte(':')
		child, err := p.patch(childValue, touched[m.name], depth+1)
		if err != nil {
			return 0, err
		}
		p.members[memStart+i] = member{name: m.name, keyStart: int32(keyStart), keyEnd: int32(keyEnd), index: int32(child)}
	}
	p.raw.WriteByte('}')
	p.nodes[index] = node{start: int32(start), end: int32(p.raw.Len()), childStart: int32(memStart), childLen: int32(count), kind: Object}
	return index, nil
}

func (p *patcher) objectMembers(v Value, path string, touched map[string]string) {
	src := v.data.nodes[v.index]
	start := len(p.members)
	for segment, childPath := range p.childPaths(path) {
		name, _ := unescapeSegment(segment)
		touched[name] = childPath
	}
	seen := make(map[string]bool, len(touched))
	for _, m := range v.data.members[src.childStart : src.childStart+src.childLen] {
		if childPath, ok := touched[m.name]; ok {
			seen[m.name] = true
			if p.byPath[childPath].change.Remove {
				continue
			}
		}
		p.members = append(p.members, m)
	}
	if len(touched) > len(seen) {
		for segment, childPath := range p.childPaths(path) {
			name, _ := unescapeSegment(segment)
			if _, direct := p.byPath[childPath]; direct && !seen[name] {
				p.members = append(p.members, member{name: name, index: -1})
			}
		}
	}
	if p.sortRoot && path == "" {
		slices.SortFunc(p.members[start:], func(a, b member) int {
			return strings.Compare(a.name, b.name)
		})
	}
}

// Subdocument makes this value the root of a document. It shares immutable
// source text and rebases byte offsets and child indexes without parsing again.
func (v Value) Subdocument() (Document, error) {
	if v.data == nil {
		return Document{}, errors.New("missing source")
	}
	start, end := v.Bounds()
	src := v.data
	p := patcher{
		limits:   src.limits,
		nodes:    make([]node, 0, min(len(src.nodes), end-start)),
		members:  make([]member, 0, min(len(src.members), (end-start)/4)),
		elements: make([]int32, 0, min(len(src.elements), (end-start)/2)),
	}
	if _, err := p.copySubtree(src, v.index, -start, 0); err != nil {
		return Document{}, err
	}
	return Document{data: &document{raw: src.raw[start:end], nodes: p.nodes, members: p.members, elements: p.elements, limits: src.limits}}, nil
}

func (p *patcher) copySubtree(src *document, srcIdx, byteDelta, depth int) (int, error) {
	if depth > p.limits.MaxDepth {
		return 0, &SourceError{Code: "depth_limit"}
	}
	dstIdx, err := p.reserve()
	if err != nil {
		return 0, err
	}
	n := src.nodes[srcIdx]
	delta := int32(byteDelta)
	copied := n
	copied.start += delta
	copied.end += delta
	switch n.kind {
	case Object:
		start := reserveChildren(&p.members, int(n.childLen))
		copied.childStart = int32(start)
		for i, m := range src.members[n.childStart : n.childStart+n.childLen] {
			child, err := p.copySubtree(src, int(m.index), byteDelta, depth+1)
			if err != nil {
				return 0, err
			}
			p.members[start+i] = member{name: m.name, keyStart: m.keyStart + delta, keyEnd: m.keyEnd + delta, index: int32(child)}
		}
	case Array:
		start := reserveChildren(&p.elements, int(n.childLen))
		copied.childStart = int32(start)
		for i, childIdx := range src.elements[n.childStart : n.childStart+n.childLen] {
			child, err := p.copySubtree(src, int(childIdx), byteDelta, depth+1)
			if err != nil {
				return 0, err
			}
			p.elements[start+i] = int32(child)
		}
	}
	p.nodes[dstIdx] = copied
	return dstIdx, nil
}

func appendJSONKey(out *strings.Builder, s string) {
	if plainEndASCII(s, 0) == len(s) {
		out.WriteByte('"')
		out.WriteString(s)
		out.WriteByte('"')
		return
	}
	encoded, _ := json.Marshal(s)
	out.Write(encoded)
}
