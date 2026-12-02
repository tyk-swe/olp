package oif

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
	"unsafe"
)

const seenMapThreshold = 16

type parser struct {
	d            *document
	at           int
	validateUTF8 bool
	nodeCount    int
	inlineNodes  [8]node
	overflow     []node
	memCount     int
	inlineMem    [8]member
	overflowMem  []member
	elemCount    int
	inlineElem   [8]int32
	overflowElem []int32
}

func (p *parser) fail(code string) error { return &SourceError{code, p.at} }

// Parser reuses index buffers across sequential single-goroutine parses.
// The returned Document is valid only until the next parse call on the same Parser.
type Parser struct {
	doc      document
	nodes    []node
	members  []member
	elements []int32
}

const maxRetainedNodes = 2048

func (r *Parser) ParseValidString(data string, limits Limits) (Document, error) {
	return r.parse(data, limits, false)
}

func (r *Parser) ParseString(data string, limits Limits) (Document, error) {
	return r.parse(data, limits, true)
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
		r.nodes, r.members, r.elements = nil, nil, nil
	}
	r.doc = document{raw: data, limits: limits}
	p := parser{
		d:            &r.doc,
		validateUTF8: validateUTF8,
		overflow:     r.nodes[:0],
		overflowMem:  r.members[:0],
		overflowElem: r.elements[:0],
	}
	if p.overflow == nil {
		p.overflow = make([]node, 0, 16)
	}
	if p.overflowMem == nil {
		p.overflowMem = make([]member, 0, 16)
	}
	if p.overflowElem == nil {
		p.overflowElem = make([]int32, 0, 8)
	}
	if _, err := p.value(0); err != nil {
		r.nodes, r.members, r.elements = p.overflow[:0], p.overflowMem[:0], p.overflowElem[:0]
		if validateUTF8 && !utf8.ValidString(data) {
			return Document{}, &SourceError{Code: "invalid_utf8"}
		}
		return Document{}, err
	}
	p.space()
	if p.at != len(data) {
		r.nodes, r.members, r.elements = p.overflow[:0], p.overflowMem[:0], p.overflowElem[:0]
		if validateUTF8 && !utf8.ValidString(data[p.at:]) {
			return Document{}, &SourceError{Code: "invalid_utf8"}
		}
		return Document{}, p.fail("trailing_data")
	}
	r.nodes, r.members, r.elements = p.overflow, p.overflowMem, p.overflowElem
	r.doc.nodes, r.doc.members, r.doc.elements = r.nodes, r.members, r.elements
	return Document{&r.doc}, nil
}

func (p *parser) reserveNode() int {
	index := p.nodeCount
	p.nodeCount++
	if p.overflow == nil {
		if index < len(p.inlineNodes) {
			return index
		}
		p.overflow = make([]node, index, min(p.d.limits.MaxNodes, index*2))
		copy(p.overflow, p.inlineNodes[:])
	}
	p.overflow = append(p.overflow, node{})
	return index
}

func (p *parser) storeNode(index int, value node) {
	if p.overflow == nil {
		p.inlineNodes[index] = value
		return
	}
	p.overflow[index] = value
}

func (p *parser) nodes() []node {
	if p.overflow != nil {
		return p.overflow
	}
	nodes := make([]node, p.nodeCount)
	copy(nodes, p.inlineNodes[:p.nodeCount])
	return nodes
}

func (p *parser) appendMembers(src []member) (int32, int32) {
	if len(src) == 0 {
		return 0, 0
	}
	start := p.memCount
	end := start + len(src)
	if p.overflowMem == nil && end <= len(p.inlineMem) {
		copy(p.inlineMem[start:end], src)
		p.memCount = end
		return int32(start), int32(len(src))
	}
	if p.overflowMem == nil {
		p.overflowMem = make([]member, start, max(end, 16))
		copy(p.overflowMem, p.inlineMem[:start])
	}
	p.overflowMem = append(p.overflowMem, src...)
	p.memCount = end
	return int32(start), int32(len(src))
}

func (p *parser) appendElements(src []int32) (int32, int32) {
	if len(src) == 0 {
		return 0, 0
	}
	start := p.elemCount
	end := start + len(src)
	if p.overflowElem == nil && end <= len(p.inlineElem) {
		copy(p.inlineElem[start:end], src)
		p.elemCount = end
		return int32(start), int32(len(src))
	}
	if p.overflowElem == nil {
		p.overflowElem = make([]int32, start, max(end, 16))
		copy(p.overflowElem, p.inlineElem[:start])
	}
	p.overflowElem = append(p.overflowElem, src...)
	p.elemCount = end
	return int32(start), int32(len(src))
}

func (p *parser) finalizeMembers() []member {
	if p.overflowMem != nil {
		return p.overflowMem
	}
	if p.memCount == 0 {
		return nil
	}
	out := make([]member, p.memCount)
	copy(out, p.inlineMem[:p.memCount])
	return out
}

func (p *parser) finalizeElements() []int32 {
	if p.overflowElem != nil {
		return p.overflowElem
	}
	if p.elemCount == 0 {
		return nil
	}
	out := make([]int32, p.elemCount)
	copy(out, p.inlineElem[:p.elemCount])
	return out
}

func (p *parser) space() {
	raw := p.d.raw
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
	p.space()
	if depth > p.d.limits.MaxDepth {
		return 0, p.fail("depth_limit")
	}
	if p.nodeCount >= p.d.limits.MaxNodes {
		return 0, p.fail("node_limit")
	}
	if p.at >= len(p.d.raw) {
		return 0, p.fail("unexpected_end")
	}
	index := p.reserveNode()
	n := node{start: int32(p.at)}
	var err error
	switch p.d.raw[p.at] {
	case '{':
		n.kind = Object
		n.childStart, n.childLen, err = p.objectMembers(depth)
	case '[':
		n.kind = Array
		n.childStart, n.childLen, err = p.arrayElements(depth)
	case '"':
		n.kind = String
		err = p.string()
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
	p.storeNode(index, n)
	return index, nil
}

func (p *parser) objectMembers(depth int) (int32, int32, error) {
	p.at++
	p.space()
	if p.take('}') {
		return 0, 0, nil
	}
	var buf [8]member
	members := buf[:0]
	var seen map[string]bool
	for {
		p.space()
		keyStart := p.at
		if err := p.string(); err != nil {
			return 0, 0, err
		}
		keyEnd := p.at
		name := p.d.raw[keyStart+1 : keyEnd-1]
		if strings.IndexByte(name, '\\') >= 0 {
			var decoded string
			_ = json.Unmarshal([]byte(p.d.raw[keyStart:keyEnd]), &decoded)
			name = decoded
		}
		if seen == nil {
			for i := range members {
				if members[i].name == name {
					return 0, 0, p.fail("duplicate_key")
				}
			}
			if len(members) == seenMapThreshold {
				seen = make(map[string]bool, seenMapThreshold*2)
				for i := range members {
					seen[members[i].name] = true
				}
				seen[name] = true
			}
		} else {
			if seen[name] {
				return 0, 0, p.fail("duplicate_key")
			}
			seen[name] = true
		}
		p.space()
		if !p.take(':') {
			return 0, 0, p.fail("expected_colon")
		}
		child, err := p.value(depth + 1)
		if err != nil {
			return 0, 0, err
		}
		members = append(members, member{name: name, keyStart: int32(keyStart), keyEnd: int32(keyEnd), index: int32(child)})
		p.space()
		if p.take('}') {
			start, count := p.appendMembers(members)
			return start, count, nil
		}
		if !p.take(',') {
			return 0, 0, p.fail("expected_object_end")
		}
	}
}

func (p *parser) arrayElements(depth int) (int32, int32, error) {
	p.at++
	p.space()
	if p.take(']') {
		return 0, 0, nil
	}
	var buf [8]int32
	elements := buf[:0]
	for {
		child, err := p.value(depth + 1)
		if err != nil {
			return 0, 0, err
		}
		elements = append(elements, int32(child))
		p.space()
		if p.take(']') {
			start, count := p.appendElements(elements)
			return start, count, nil
		}
		if !p.take(',') {
			return 0, 0, p.fail("expected_array_end")
		}
	}
}

func (p *parser) take(c byte) bool {
	if p.at < len(p.d.raw) && p.d.raw[p.at] == c {
		p.at++
		return true
	}
	return false
}

func (p *parser) literal(s string) bool {
	if strings.HasPrefix(p.d.raw[p.at:], s) {
		p.at += len(s)
		return true
	}
	return false
}

func (p *parser) digits() int {
	start := p.at
	raw := p.d.raw
	at := p.at
	for at < len(raw) && raw[at] >= '0' && raw[at] <= '9' {
		at++
	}
	p.at = at
	return at - start
}

func (p *parser) number() error {
	p.take('-')
	if p.at >= len(p.d.raw) {
		return p.fail("invalid_number")
	}
	if !p.take('0') {
		if p.d.raw[p.at] < '1' || p.d.raw[p.at] > '9' {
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

func (p *parser) hex() (uint64, error) {
	if len(p.d.raw)-p.at < 4 {
		return 0, p.fail("invalid_unicode_escape")
	}
	n, err := strconv.ParseUint(p.d.raw[p.at:p.at+4], 16, 16)
	if err != nil {
		return 0, p.fail("invalid_unicode_escape")
	}
	p.at += 4
	return n, nil
}

func plainEnd(s string, i int) int {
	const ones, highs = 0x0101010101010101, 0x8080808080808080
	for ; len(s)-i >= 8; i += 8 {
		b := s[i : i+8]
		w := uint64(b[0]) | uint64(b[1])<<8 | uint64(b[2])<<16 | uint64(b[3])<<24 |
			uint64(b[4])<<32 | uint64(b[5])<<40 | uint64(b[6])<<48 | uint64(b[7])<<56
		quote, slash := w^(ones*'"'), w^(ones*'\\')
		if ((w-ones*0x20)&^w|(quote-ones)&^quote|(slash-ones)&^slash)&highs != 0 {
			break
		}
	}
	for ; i < len(s); i++ {
		if c := s[i]; c == '"' || c == '\\' || c < 0x20 {
			break
		}
	}
	return i
}

// plainEndASCII stops at any quote, backslash, control byte, or non-ASCII byte
// so string scanning validates UTF-8 in the same pass as JSON lexing.
func plainEndASCII(s string, i int) int {
	const ones, highs = 0x0101010101010101, 0x8080808080808080
	for ; len(s)-i >= 8; i += 8 {
		b := s[i : i+8]
		w := uint64(b[0]) | uint64(b[1])<<8 | uint64(b[2])<<16 | uint64(b[3])<<24 |
			uint64(b[4])<<32 | uint64(b[5])<<40 | uint64(b[6])<<48 | uint64(b[7])<<56
		quote, slash := w^(ones*'"'), w^(ones*'\\')
		if (w|(w-ones*0x20)|((quote-ones)&^quote)|((slash-ones)&^slash))&highs != 0 {
			break
		}
	}
	for ; i < len(s); i++ {
		if c := s[i]; c == '"' || c == '\\' || c < 0x20 || c >= utf8.RuneSelf {
			break
		}
	}
	return i
}

func (p *parser) string() error {
	if !p.take('"') {
		return p.fail("expected_string")
	}
	raw := p.d.raw
	for {
		if p.validateUTF8 {
			p.at = plainEndASCII(raw, p.at)
		} else {
			p.at = plainEnd(raw, p.at)
		}
		if p.at >= len(raw) {
			break
		}
		c := raw[p.at]
		if c >= utf8.RuneSelf {
			r, size := utf8.DecodeRuneInString(raw[p.at:])
			if r == utf8.RuneError && size == 1 {
				return p.fail("invalid_utf8")
			}
			p.at += size
			continue
		}
		p.at++
		if c == '"' {
			return nil
		}
		if c < 0x20 {
			return p.fail("string_control_character")
		}
		if c != '\\' {
			continue
		}
		if err := p.escape(); err != nil {
			return err
		}
	}
	return p.fail("unterminated_string")
}

func (p *parser) escape() error {
	if p.at >= len(p.d.raw) {
		return p.fail("invalid_escape")
	}
	c := p.d.raw[p.at]
	p.at++
	switch c {
	case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
		return nil
	case 'u':
		n, err := p.hex()
		if err != nil {
			return err
		}
		if n >= 0xDC00 && n <= 0xDFFF {
			return p.fail("unpaired_surrogate")
		}
		if n >= 0xD800 && n <= 0xDBFF {
			if !p.take('\\') || !p.take('u') {
				return p.fail("unpaired_surrogate")
			}
			low, err := p.hex()
			if err != nil {
				return err
			}
			if low < 0xDC00 || low > 0xDFFF {
				return p.fail("unpaired_surrogate")
			}
		}
		return nil
	default:
		return p.fail("invalid_escape")
	}
}
