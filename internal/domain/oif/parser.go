package oif

import (
	"encoding/json"
	"math"
	"strings"
	"unicode/utf8"
	"unsafe"
)

const seenMapThreshold = 16

type parser struct {
	raw                string
	at                 int
	validateUTF8       bool
	allowDuplicateKeys bool
	hasDuplicateKeys   bool
	maxDepth           int
	maxNodes           int
	nodesBuf           []node
	membersBuf         []member
	elementsBuf        []int32
	scratchMem         []member
	scratchElem        []int32
}

func (p *parser) fail(code string) error { return &SourceError{code, p.at} }

// Parser reuses index buffers across sequential single-goroutine parses.
// The returned Document is valid only until the next parse call on the same Parser.
type Parser struct {
	doc         document
	nodes       []node
	members     []member
	elements    []int32
	scratchMem  []member
	scratchElem []int32
}

const maxRetainedNodes = 2048

func (r *Parser) ParseValidString(data string, limits Limits) (Document, error) {
	return r.parse(data, limits, false)
}

// ParseBytesView parses data without copying it; callers must not mutate data
// while reading the returned Document and must copy any strings kept beyond it.
func (r *Parser) ParseBytesView(data []byte, limits Limits, validUTF8 bool) (Document, error) {
	return r.parse(unsafe.String(unsafe.SliceData(data), len(data)), limits, !validUTF8)
}

func (r *Parser) parse(data string, limits Limits, validateUTF8 bool) (Document, error) {
	limits = limits.effective()
	if len(data) > limits.MaxBytes || len(data) > math.MaxInt32 {
		return Document{}, &SourceError{Code: "byte_limit"}
	}
	if cap(r.nodes) > maxRetainedNodes {
		r.nodes, r.members, r.elements, r.scratchMem, r.scratchElem = nil, nil, nil, nil, nil
	}
	if r.nodes == nil {
		r.nodes = make([]node, 0, 16)
	}
	if r.members == nil {
		r.members = make([]member, 0, 16)
	}
	if r.elements == nil {
		r.elements = make([]int32, 0, 8)
	}
	if r.scratchMem == nil {
		r.scratchMem = make([]member, 0, 16)
	}
	if r.scratchElem == nil {
		r.scratchElem = make([]int32, 0, 8)
	}
	r.doc = document{raw: data, limits: limits}
	p := parser{
		raw:                data,
		validateUTF8:       validateUTF8,
		allowDuplicateKeys: limits.AllowDuplicateKeys,
		maxDepth:           limits.MaxDepth,
		maxNodes:           limits.MaxNodes,
		nodesBuf:           r.nodes[:0],
		membersBuf:         r.members[:0],
		elementsBuf:        r.elements[:0],
		scratchMem:         r.scratchMem[:0],
		scratchElem:        r.scratchElem[:0],
	}
	if _, err := p.value(0); err != nil {
		r.nodes, r.members, r.elements = p.nodesBuf[:0], p.membersBuf[:0], p.elementsBuf[:0]
		r.scratchMem, r.scratchElem = p.scratchMem[:0], p.scratchElem[:0]
		if validateUTF8 && !utf8.ValidString(data) {
			return Document{}, &SourceError{Code: "invalid_utf8"}
		}
		return Document{}, err
	}
	p.space()
	if p.at != len(data) {
		r.nodes, r.members, r.elements = p.nodesBuf[:0], p.membersBuf[:0], p.elementsBuf[:0]
		r.scratchMem, r.scratchElem = p.scratchMem[:0], p.scratchElem[:0]
		if validateUTF8 && !utf8.ValidString(data[p.at:]) {
			return Document{}, &SourceError{Code: "invalid_utf8"}
		}
		return Document{}, p.fail("trailing_data")
	}
	r.nodes, r.members, r.elements = p.nodesBuf, p.membersBuf, p.elementsBuf
	r.scratchMem, r.scratchElem = p.scratchMem[:0], p.scratchElem[:0]
	r.doc.nodes, r.doc.members, r.doc.elements = r.nodes, r.members, r.elements
	if p.hasDuplicateKeys {
		normDoc, err := normalizeDocument(&r.doc)
		if err != nil {
			r.nodes, r.members, r.elements = r.nodes[:0], r.members[:0], r.elements[:0]
			return Document{}, err
		}
		r.doc = *normDoc
		r.nodes, r.members, r.elements = r.doc.nodes, r.doc.members, r.doc.elements
	}
	return Document{&r.doc}, nil
}

type normalizer struct {
	src      *document
	limits   Limits
	raw      strings.Builder
	nodes    []node
	members  []member
	elements []int32
}

func normalizeDocument(src *document) (*document, error) {
	limits := src.limits.effective()
	n := normalizer{
		src:      src,
		limits:   limits,
		nodes:    make([]node, 0, min(limits.MaxNodes, len(src.nodes))),
		members:  make([]member, 0, len(src.members)),
		elements: make([]int32, 0, len(src.elements)),
	}
	n.raw.Grow(min(limits.MaxBytes, len(src.raw)))
	if _, err := n.copyNode(0, 0); err != nil {
		return nil, err
	}
	if n.raw.Len() > limits.MaxBytes || n.raw.Len() > math.MaxInt32 {
		return nil, &SourceError{Code: "byte_limit"}
	}
	raw := n.raw.String()
	for i := range n.members {
		m := &n.members[i]
		if int(m.keyEnd-m.keyStart)-2 == len(m.name) && raw[m.keyStart+1:m.keyEnd-1] == m.name {
			m.name = raw[m.keyStart+1 : m.keyEnd-1]
		}
	}
	return &document{
		raw:      raw,
		nodes:    n.nodes,
		members:  n.members,
		elements: n.elements,
		limits:   limits,
	}, nil
}

func (n *normalizer) copyNode(srcIdx, depth int) (int, error) {
	if depth > n.limits.MaxDepth {
		return 0, &SourceError{Code: "depth_limit"}
	}
	if len(n.nodes) >= n.limits.MaxNodes {
		return 0, &SourceError{Code: "node_limit"}
	}
	dstIdx := len(n.nodes)
	n.nodes = append(n.nodes, node{})
	orig := n.src.nodes[srcIdx]
	start := n.raw.Len()
	switch orig.kind {
	case Object:
		n.raw.WriteByte('{')
		memStart := reserveChildren(&n.members, int(orig.childLen))
		for i, m := range n.src.members[orig.childStart : orig.childStart+orig.childLen] {
			if i > 0 {
				n.raw.WriteByte(',')
			}
			keyStart := n.raw.Len()
			n.raw.WriteString(n.src.raw[m.keyStart:m.keyEnd])
			keyEnd := n.raw.Len()
			n.raw.WriteByte(':')
			if n.raw.Len() > n.limits.MaxBytes {
				return 0, &SourceError{Code: "byte_limit"}
			}
			child, err := n.copyNode(int(m.index), depth+1)
			if err != nil {
				return 0, err
			}
			n.members[memStart+i] = member{name: m.name, keyStart: int32(keyStart), keyEnd: int32(keyEnd), index: int32(child)}
		}
		n.raw.WriteByte('}')
		if n.raw.Len() > n.limits.MaxBytes {
			return 0, &SourceError{Code: "byte_limit"}
		}
		n.nodes[dstIdx] = node{start: int32(start), end: int32(n.raw.Len()), childStart: int32(memStart), childLen: orig.childLen, kind: Object}
	case Array:
		n.raw.WriteByte('[')
		elemStart := reserveChildren(&n.elements, int(orig.childLen))
		for i, childIdx := range n.src.elements[orig.childStart : orig.childStart+orig.childLen] {
			if i > 0 {
				n.raw.WriteByte(',')
			}
			child, err := n.copyNode(int(childIdx), depth+1)
			if err != nil {
				return 0, err
			}
			n.elements[elemStart+i] = int32(child)
		}
		n.raw.WriteByte(']')
		if n.raw.Len() > n.limits.MaxBytes {
			return 0, &SourceError{Code: "byte_limit"}
		}
		n.nodes[dstIdx] = node{start: int32(start), end: int32(n.raw.Len()), childStart: int32(elemStart), childLen: orig.childLen, kind: Array}
	default:
		n.raw.WriteString(n.src.raw[orig.start:orig.end])
		if n.raw.Len() > n.limits.MaxBytes {
			return 0, &SourceError{Code: "byte_limit"}
		}
		n.nodes[dstIdx] = node{start: int32(start), end: int32(n.raw.Len()), kind: orig.kind, escaped: orig.escaped}
	}
	return dstIdx, nil
}

func detachInline[T any](buf []T, inline *T) []T {
	if len(buf) == 0 {
		return nil
	}
	if &buf[0] != inline {
		return buf
	}
	out := make([]T, len(buf))
	copy(out, buf)
	return out
}

func (p *parser) space() {
	raw := p.raw
	at := p.at
	for at < len(raw) {
		switch raw[at] {
		case ' ', '\n', '\r', '\t':
			at++
		default:
			p.at = at
			return
		}
	}
	p.at = at
}

func (p *parser) value(depth int) (int, error) {
	if p.at < len(p.raw) && p.raw[p.at] <= ' ' {
		p.space()
	}
	if depth > p.maxDepth {
		return 0, p.fail("depth_limit")
	}
	if len(p.nodesBuf) >= p.maxNodes {
		return 0, p.fail("node_limit")
	}
	if p.at >= len(p.raw) {
		return 0, p.fail("unexpected_end")
	}
	index := len(p.nodesBuf)
	p.nodesBuf = append(p.nodesBuf, node{})
	n := node{start: int32(p.at)}
	var err error
	switch p.raw[p.at] {
	case '{':
		n.kind = Object
		n.childStart, n.childLen, err = p.objectMembers(depth)
	case '[':
		n.kind = Array
		n.childStart, n.childLen, err = p.arrayElements(depth)
	case '"':
		n.kind = String
		n.escaped, err = p.string()
	case 'n':
		n.kind = Null
		if !p.literal("null") {
			err = p.fail("invalid_literal")
		}
	case 't':
		n.kind = Boolean
		if !p.literal("true") {
			err = p.fail("invalid_literal")
		}
	case 'f':
		n.kind = Boolean
		if !p.literal("false") {
			err = p.fail("invalid_literal")
		}
	default:
		n.kind = Number
		err = p.number()
	}
	if err != nil {
		return 0, err
	}
	n.end = int32(p.at)
	p.nodesBuf[index] = n
	return index, nil
}

func (p *parser) objectMembers(depth int) (int32, int32, error) {
	raw := p.raw
	p.at++
	if p.at < len(raw) && raw[p.at] <= ' ' {
		p.space()
	}
	if p.at < len(raw) && raw[p.at] == '}' {
		p.at++
		return 0, 0, nil
	}
	base := len(p.scratchMem)
	var seen map[string]int
	for {
		if p.at < len(raw) && raw[p.at] <= ' ' {
			p.space()
		}
		keyStart := p.at
		escaped, err := p.string()
		if err != nil {
			return 0, 0, err
		}
		keyEnd := p.at
		name := raw[keyStart+1 : keyEnd-1]
		if escaped {
			var decoded string
			_ = json.Unmarshal([]byte(raw[keyStart:keyEnd]), &decoded)
			name = decoded
		}
		members := p.scratchMem[base:]
		dupIndex := -1
		if seen == nil {
			for i := range members {
				if members[i].name == name {
					dupIndex = i
					break
				}
			}
			if dupIndex < 0 && len(members) == seenMapThreshold {
				seen = make(map[string]int, seenMapThreshold*2)
				for i := range members {
					seen[members[i].name] = i
				}
			}
		} else if existing, ok := seen[name]; ok {
			dupIndex = existing
		}
		if dupIndex >= 0 {
			if !p.allowDuplicateKeys {
				return 0, 0, p.fail("duplicate_key")
			}
			p.hasDuplicateKeys = true
		}
		if p.at < len(raw) && raw[p.at] <= ' ' {
			p.space()
		}
		if p.at >= len(raw) || raw[p.at] != ':' {
			return 0, 0, p.fail("expected_colon")
		}
		p.at++
		slot := len(p.scratchMem)
		if dupIndex < 0 {
			p.scratchMem = append(p.scratchMem, member{})
		}
		child, err := p.value(depth + 1)
		if err != nil {
			return 0, 0, err
		}
		entry := member{name: name, keyStart: int32(keyStart), keyEnd: int32(keyEnd), index: int32(child)}
		if dupIndex >= 0 {
			p.scratchMem[base+dupIndex] = entry
		} else {
			if seen != nil {
				seen[name] = slot - base
			}
			p.scratchMem[slot] = entry
		}
		if p.at < len(raw) && raw[p.at] <= ' ' {
			p.space()
		}
		if p.at < len(raw) && raw[p.at] == '}' {
			p.at++
			final := p.scratchMem[base:]
			start := int32(len(p.membersBuf))
			p.membersBuf = append(p.membersBuf, final...)
			p.scratchMem = p.scratchMem[:base]
			return start, int32(len(final)), nil
		}
		if p.at >= len(raw) || raw[p.at] != ',' {
			return 0, 0, p.fail("expected_object_end")
		}
		p.at++
	}
}

func (p *parser) arrayElements(depth int) (int32, int32, error) {
	raw := p.raw
	p.at++
	if p.at < len(raw) && raw[p.at] <= ' ' {
		p.space()
	}
	if p.at < len(raw) && raw[p.at] == ']' {
		p.at++
		return 0, 0, nil
	}
	base := len(p.scratchElem)
	for {
		slot := len(p.scratchElem)
		p.scratchElem = append(p.scratchElem, 0)
		child, err := p.value(depth + 1)
		if err != nil {
			return 0, 0, err
		}
		p.scratchElem[slot] = int32(child)
		if p.at < len(raw) && raw[p.at] <= ' ' {
			p.space()
		}
		if p.at < len(raw) && raw[p.at] == ']' {
			p.at++
			final := p.scratchElem[base:]
			start := int32(len(p.elementsBuf))
			p.elementsBuf = append(p.elementsBuf, final...)
			p.scratchElem = p.scratchElem[:base]
			return start, int32(len(final)), nil
		}
		if p.at >= len(raw) || raw[p.at] != ',' {
			return 0, 0, p.fail("expected_array_end")
		}
		p.at++
	}
}

func (p *parser) take(c byte) bool {
	if p.at < len(p.raw) && p.raw[p.at] == c {
		p.at++
		return true
	}
	return false
}

func (p *parser) literal(s string) bool {
	if strings.HasPrefix(p.raw[p.at:], s) {
		p.at += len(s)
		return true
	}
	return false
}

func (p *parser) digits() int {
	start := p.at
	raw := p.raw
	at := p.at
	for at < len(raw) && raw[at] >= '0' && raw[at] <= '9' {
		at++
	}
	p.at = at
	return at - start
}

func (p *parser) number() error {
	p.take('-')
	if p.at >= len(p.raw) {
		return p.fail("invalid_number")
	}
	if !p.take('0') {
		if p.raw[p.at] < '1' || p.raw[p.at] > '9' {
			return p.fail("invalid_number")
		}
		p.digits()
	}
	if p.take('.') && p.digits() == 0 {
		return p.fail("invalid_number")
	}
	if p.take('e') || p.take('E') {
		if !p.take('+') {
			p.take('-')
		}
		if p.digits() == 0 {
			return p.fail("invalid_number")
		}
	}
	return nil
}
