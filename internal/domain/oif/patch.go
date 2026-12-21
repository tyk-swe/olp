package oif

import (
	"encoding/json"
	"errors"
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
	_, err := unescape(c.Pointer[i+1:])
	return err
}

func (p *patcher) reserve() (int, error) {
	if len(p.nodes) >= p.limits.MaxNodes {
		return 0, &SourceError{Code: "node_limit"}
	}
	index := len(p.nodes)
	p.nodes = append(p.nodes, node{})
	return index, nil
}

func hasPathPrefix(candidate, parent string) bool {
	if parent == "" {
		return len(candidate) > 0 && candidate[0] == '/'
	}
	return len(candidate) > len(parent) && candidate[len(parent)] == '/' && candidate[:len(parent)] == parent
}

func (p *patcher) hasDescendant(path string) bool {
	if len(p.paths) == 0 {
		return false
	}
	if path == "" {
		return true
	}
	// p.paths is sorted; binary search for the first entry >= path + "/".
	n := len(p.paths)
	lo, hi := 0, n
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		c := p.paths[mid]
		var less bool
		if len(c) <= len(path) {
			less = c <= path
		} else if c[:len(path)] != path {
			less = c[:len(path)] < path
		} else {
			less = c[len(path)] < '/'
		}
		if less {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo < n && hasPathPrefix(p.paths[lo], path)
}

func (p *patcher) patch(v Value, path string, depth int) (int, error) {
	if pc, ok := p.byPath[path]; ok {
		base := p.raw.Len()
		p.raw.WriteString(pc.change.Value)
		if p.raw.Len() > p.limits.MaxBytes {
			return 0, &SourceError{Code: "byte_limit"}
		}
		return p.copySubtree(pc.doc.data, 0, base, depth)
	}
	if !p.hasDescendant(path) && !(p.sortRoot && depth == 0 && v.Kind() == Object) {
		n := v.data.nodes[v.index]
		base := p.raw.Len()
		p.raw.WriteString(v.data.raw[n.start:n.end])
		if p.raw.Len() > p.limits.MaxBytes {
			return 0, &SourceError{Code: "byte_limit"}
		}
		return p.copySubtree(v.data, v.index, base-int(n.start), depth)
	}
	if depth > p.limits.MaxDepth {
		return 0, &SourceError{Code: "depth_limit"}
	}
	if v.Kind() == Array {
		return p.patchArray(v, path, depth)
	}
	if p.sortRoot && depth == 0 {
		return p.patchObjectSorted(v, path, depth)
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
	var inline [8]int32
	elems := inline[:0]
	for i, childIdx := range srcElems {
		if i > 0 {
			p.raw.WriteByte(',')
		}
		next, err := p.patch(Value{v.data, int(childIdx)}, Pointer(path, strconv.Itoa(i)), depth+1)
		if err != nil {
			return 0, err
		}
		elems = append(elems, int32(next))
	}
	p.raw.WriteByte(']')
	elemStart := len(p.elements)
	p.elements = append(p.elements, elems...)
	p.nodes[index] = node{start: int32(start), end: int32(p.raw.Len()), childStart: int32(elemStart), childLen: int32(len(elems)), kind: Array}
	return index, nil
}

type objectPatchEntry struct {
	name      string
	childPath string
	existing  *member
}

func (p *patcher) patchObject(v Value, path string, depth int) (int, error) {
	return p.patchObjectMode(v, path, depth, false)
}

func (p *patcher) patchObjectSorted(v Value, path string, depth int) (int, error) {
	return p.patchObjectMode(v, path, depth, true)
}

func (p *patcher) patchObjectMode(v Value, path string, depth int, sorted bool) (int, error) {
	index, err := p.reserve()
	if err != nil {
		return 0, err
	}
	entries := p.objectEntries(v, path, sorted)
	start := p.raw.Len()
	p.raw.WriteByte('{')
	var inline [16]member
	members := inline[:0]
	if len(entries) > len(inline) {
		members = make([]member, 0, len(entries))
	}
	for i, entry := range entries {
		if i > 0 {
			p.raw.WriteByte(',')
		}
		keyStart := p.raw.Len()
		if entry.existing != nil {
			p.raw.WriteString(v.data.raw[entry.existing.keyStart:entry.existing.keyEnd])
		} else {
			appendJSONKey(&p.raw, entry.name)
		}
		keyEnd := p.raw.Len()
		p.raw.WriteByte(':')
		var child int
		if entry.existing != nil && entry.childPath == "" {
			// Unmodified subtree: copy directly without path/map lookups.
			n := v.data.nodes[entry.existing.index]
			base := p.raw.Len()
			p.raw.WriteString(v.data.raw[n.start:n.end])
			if p.raw.Len() > p.limits.MaxBytes {
				return 0, &SourceError{Code: "byte_limit"}
			}
			child, err = p.copySubtree(v.data, int(entry.existing.index), base-int(n.start), depth+1)
		} else {
			var childValue Value
			if entry.existing != nil {
				childValue = Value{v.data, int(entry.existing.index)}
			}
			child, err = p.patch(childValue, entry.childPath, depth+1)
		}
		if err != nil {
			return 0, err
		}
		members = append(members, member{name: entry.name, keyStart: int32(keyStart), keyEnd: int32(keyEnd), index: int32(child)})
	}
	p.raw.WriteByte('}')
	memStart := len(p.members)
	p.members = append(p.members, members...)
	p.nodes[index] = node{start: int32(start), end: int32(p.raw.Len()), childStart: int32(memStart), childLen: int32(len(members)), kind: Object}
	return index, nil
}

func (p *patcher) objectEntries(v Value, path string, sorted bool) []objectPatchEntry {
	src := v.data.nodes[v.index]
	srcMembers := v.data.members[src.childStart : src.childStart+src.childLen]
	var touched map[string]string
	var added []objectPatchEntry
	prefixLen := len(path) + 1
	for _, candidate := range p.paths {
		if !hasPathPrefix(candidate, path) {
			continue
		}
		rest := candidate[prefixLen:]
		slash := strings.IndexByte(rest, '/')
		direct := slash < 0
		seg := rest
		if !direct {
			seg = rest[:slash]
		}
		name, _ := unescape(seg)
		if touched == nil {
			touched = make(map[string]string, 4)
		}
		if direct {
			touched[name] = candidate
		} else if _, exists := touched[name]; !exists {
			touched[name] = candidate[:prefixLen+slash]
		}
	}
	entries := make([]objectPatchEntry, 0, len(srcMembers)+len(touched))
	var seenTouched map[string]bool
	if len(touched) > 0 {
		seenTouched = make(map[string]bool, len(touched))
	}
	for i := range srcMembers {
		m := &srcMembers[i]
		var childPath string
		if len(touched) > 0 {
			if cp, ok := touched[m.name]; ok {
				seenTouched[m.name] = true
				if pc, found := p.byPath[cp]; found && pc.change.Remove {
					continue
				}
				childPath = cp
			}
		}
		entries = append(entries, objectPatchEntry{name: m.name, childPath: childPath, existing: m})
	}
	if len(touched) > len(seenTouched) {
		for _, candidate := range p.paths {
			if !hasPathPrefix(candidate, path) {
				continue
			}
			rest := candidate[prefixLen:]
			if strings.IndexByte(rest, '/') >= 0 {
				continue
			}
			name, _ := unescape(rest)
			if seenTouched[name] {
				continue
			}
			added = append(added, objectPatchEntry{name: name, childPath: candidate})
		}
		entries = append(entries, added...)
	}
	if sorted && len(entries) > 1 {
		alreadySorted := true
		for i := 1; i < len(entries); i++ {
			if entries[i-1].name > entries[i].name {
				alreadySorted = false
				break
			}
		}
		if !alreadySorted {
			slices.SortFunc(entries, func(a, b objectPatchEntry) int {
				return strings.Compare(a.name, b.name)
			})
		}
	}
	return entries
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
	copied := node{start: n.start + delta, end: n.end + delta, kind: n.kind, escaped: n.escaped}
	switch n.kind {
	case Object:
		if n.childLen > 0 {
			var inline [8]member
			members := inline[:0]
			if int(n.childLen) > len(inline) {
				members = make([]member, 0, n.childLen)
			}
			for _, m := range src.members[n.childStart : n.childStart+n.childLen] {
				child, err := p.copySubtree(src, int(m.index), byteDelta, depth+1)
				if err != nil {
					return 0, err
				}
				members = append(members, member{
					name:     m.name,
					keyStart: m.keyStart + delta,
					keyEnd:   m.keyEnd + delta,
					index:    int32(child),
				})
			}
			copied.childStart = int32(len(p.members))
			copied.childLen = int32(len(members))
			p.members = append(p.members, members...)
		}
	case Array:
		if n.childLen > 0 {
			var inline [8]int32
			elems := inline[:0]
			if int(n.childLen) > len(inline) {
				elems = make([]int32, 0, n.childLen)
			}
			for _, childIdx := range src.elements[n.childStart : n.childStart+n.childLen] {
				child, err := p.copySubtree(src, int(childIdx), byteDelta, depth+1)
				if err != nil {
					return 0, err
				}
				elems = append(elems, int32(child))
			}
			copied.childStart = int32(len(p.elements))
			copied.childLen = int32(len(elems))
			p.elements = append(p.elements, elems...)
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
