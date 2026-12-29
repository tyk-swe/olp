// Package oif owns source-preserving, in-process operation contracts. It does
// not depend on a provider dialect, transport, or durable-state implementation.
package oif

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

type Kind uint8

const (
	Absent Kind = iota
	Null
	Boolean
	Number
	String
	Array
	Object
)

// Limits bounds bytes, nesting and total values independently. Zero selects
// the default; callers may supply their already-enforced transport byte cap.
type Limits struct {
	MaxBytes, MaxDepth, MaxNodes int
	AllowDuplicateKeys           bool
}

func (l Limits) effective() Limits {
	if l.MaxBytes <= 0 {
		l.MaxBytes = 64 << 20
	}
	if l.MaxDepth <= 0 {
		l.MaxDepth = 128
	}
	if l.MaxNodes <= 0 {
		l.MaxNodes = 1 << 20
	}
	return l
}

// SourceError never includes source text or object names, which may be secret.
type SourceError struct {
	Code   string
	Offset int
}

func (e *SourceError) Error() string {
	return fmt.Sprintf("invalid source document: %s at byte %d", e.Code, e.Offset)
}

type member struct {
	name     string
	keyStart int32
	keyEnd   int32
	index    int32
}
type node struct {
	start, end int32
	childStart int32
	childLen   int32
	kind       Kind
	escaped    bool
}
type document struct {
	raw      string
	nodes    []node
	members  []member
	elements []int32
	limits   Limits
}

// Document and Value expose no writable aliases to their single source.
type Document struct{ data *document }
type Value struct {
	data  *document
	index int
}
type Member struct {
	Name  string
	Value Value
}

func ParseJSON(data []byte, limits Limits) (Document, error) {
	return parseJSONString(data, limits, true)
}

func ParseJSONString(data string, limits Limits) (Document, error) {
	return parseJSONString(data, limits, true)
}

// ParseValidJSONString parses a JSON string whose bytes are already proven valid UTF-8.
func ParseValidJSONString(data string, limits Limits) (Document, error) {
	return parseJSONString(data, limits, false)
}

func parseJSONString[T ~[]byte | ~string](data T, limits Limits, validateUTF8 bool) (Document, error) {
	limits = limits.effective()
	if len(data) > limits.MaxBytes {
		return Document{}, &SourceError{Code: "byte_limit"}
	}
	return parseJSON(string(data), limits, validateUTF8)
}

func parseJSON(data string, limits Limits, validateUTF8 bool) (Document, error) {
	if len(data) > math.MaxInt32 {
		return Document{}, &SourceError{Code: "byte_limit"}
	}
	var inlineNodes [8]node
	var inlineMem [8]member
	var inlineElem [8]int32
	var scratchMem [8]member
	var scratchElem [8]int32
	p := parser{
		raw:                data,
		validateUTF8:       validateUTF8,
		allowDuplicateKeys: limits.AllowDuplicateKeys,
		maxDepth:           limits.MaxDepth,
		maxNodes:           limits.MaxNodes,
		nodesBuf:           inlineNodes[:0],
		membersBuf:         inlineMem[:0],
		elementsBuf:        inlineElem[:0],
		scratchMem:         scratchMem[:0],
		scratchElem:        scratchElem[:0],
	}
	if _, err := p.value(0); err != nil {
		if validateUTF8 && !utf8.ValidString(data) {
			return Document{}, &SourceError{Code: "invalid_utf8"}
		}
		return Document{}, err
	}
	p.space()
	if p.at != len(data) {
		if validateUTF8 && !utf8.ValidString(data[p.at:]) {
			return Document{}, &SourceError{Code: "invalid_utf8"}
		}
		return Document{}, p.fail("trailing_data")
	}
	if p.hasDuplicateKeys {
		d, err := normalizeDocument(&document{
			raw:      data,
			nodes:    p.nodesBuf,
			members:  p.membersBuf,
			elements: p.elementsBuf,
			limits:   limits,
		})
		if err != nil {
			return Document{}, err
		}
		return Document{d}, nil
	}
	d := &document{
		raw:      data,
		nodes:    detachInline(p.nodesBuf, &inlineNodes[0]),
		members:  detachInline(p.membersBuf, &inlineMem[0]),
		elements: detachInline(p.elementsBuf, &inlineElem[0]),
		limits:   limits,
	}
	return Document{d}, nil
}

func (d Document) Valid() bool { return d.data != nil }
func (d Document) Len() int {
	if d.data == nil {
		return 0
	}
	return len(d.data.raw)
}
func (d Document) Bytes() []byte {
	if d.data == nil {
		return nil
	}
	return []byte(d.data.raw)
}
func (d Document) Raw() string {
	if d.data == nil {
		return ""
	}
	return d.data.raw
}
func (d Document) Root() Value { return Value{data: d.data} }
func (d Document) Limits() Limits {
	if d.data == nil {
		return Limits{}.effective()
	}
	return d.data.limits
}

// WithDefaultByteLimit shares the parsed source while switching from a
// transport-specific byte cap to the default cap for subsequent transformations.
// The source must already fit the new limit. Depth and node limits are unchanged.
func (d Document) WithDefaultByteLimit() (Document, error) {
	if d.data == nil {
		return Document{}, &SourceError{Code: "missing_source"}
	}
	limit := (Limits{}).effective().MaxBytes
	if d.Len() > limit {
		return Document{}, &SourceError{Code: "byte_limit"}
	}
	if d.data.limits.MaxBytes == limit {
		return d, nil
	}
	next := *d.data
	next.limits.MaxBytes = limit
	return Document{data: &next}, nil
}

func (v Value) Kind() Kind {
	if v.data == nil {
		return Absent
	}
	return v.data.nodes[v.index].kind
}
func (v Value) Bounds() (int, int) {
	if v.data == nil {
		return 0, 0
	}
	n := v.data.nodes[v.index]
	return int(n.start), int(n.end)
}

func (v Value) Raw() string {
	if v.data == nil {
		return ""
	}
	n := v.data.nodes[v.index]
	return v.data.raw[n.start:n.end]
}
func (v Value) Bytes() []byte {
	if v.data == nil {
		return nil
	}
	return []byte(v.Raw())
}

// Text is the decoded text of a string value, in memory of its own.
func (v Value) Text() (string, bool) {
	text, shared, ok := v.text()
	if shared {
		text = strings.Clone(text)
	}
	return text, ok
}

// Chars is the decoded text of a string value, without copying unescaped strings.
func (v Value) Chars() (string, bool) {
	text, _, ok := v.text()
	return text, ok
}

func (v Value) text() (text string, shared, ok bool) {
	if v.data == nil {
		return "", false, false
	}
	n := v.data.nodes[v.index]
	if n.kind != String {
		return "", false, false
	}
	body := v.data.raw[n.start+1 : n.end-1]
	if !n.escaped {
		return body, true, true
	}
	i := strings.IndexByte(body, '\\')
	if i < 0 {
		return body, true, true
	}
	var out strings.Builder
	out.Grow(len(body))
	for i >= 0 {
		out.WriteString(body[:i])
		c := body[i+1]
		body = body[i+2:]
		switch c {
		case 'b':
			out.WriteByte('\b')
		case 'f':
			out.WriteByte('\f')
		case 'n':
			out.WriteByte('\n')
		case 'r':
			out.WriteByte('\r')
		case 't':
			out.WriteByte('\t')
		case 'u':
			r := hexRune(body[:4])
			body = body[4:]
			if r >= 0xD800 && r <= 0xDBFF && len(body) >= 6 && body[0] == '\\' && body[1] == 'u' {
				if low := hexRune(body[2:6]); low >= 0xDC00 && low <= 0xDFFF {
					r = utf16.DecodeRune(r, low)
					body = body[6:]
				} else {
					r = utf8.RuneError
				}
			} else if utf16.IsSurrogate(r) {
				r = utf8.RuneError
			}
			out.WriteRune(r)
		default:
			out.WriteByte(c)
		}
		i = strings.IndexByte(body, '\\')
	}
	out.WriteString(body)
	return out.String(), false, true
}

func hexRune(digits string) rune {
	n, _ := strconv.ParseUint(digits, 16, 16)
	return rune(n)
}

func (v Value) Len() int {
	if v.data == nil {
		return 0
	}
	n := v.data.nodes[v.index]
	if n.kind != Array && n.kind != Object {
		return 0
	}
	return int(n.childLen)
}

func (v Value) Elem(i int) Value {
	if v.data == nil {
		return Value{}
	}
	n := v.data.nodes[v.index]
	if n.kind != Array || i < 0 || i >= int(n.childLen) {
		return Value{}
	}
	return Value{v.data, int(v.data.elements[int(n.childStart)+i])}
}

func (v Value) MemberAt(i int) Member {
	if v.data == nil {
		return Member{}
	}
	n := v.data.nodes[v.index]
	if n.kind != Object || i < 0 || i >= int(n.childLen) {
		return Member{}
	}
	m := v.data.members[int(n.childStart)+i]
	return Member{Name: m.name, Value: Value{v.data, int(m.index)}}
}

func (v Value) MemberEntry(i int) (name string, keyStart, keyEnd, valStart, valEnd int, val Value) {
	if v.data == nil {
		return "", 0, 0, 0, 0, Value{}
	}
	n := v.data.nodes[v.index]
	if n.kind != Object || i < 0 || i >= int(n.childLen) {
		return "", 0, 0, 0, 0, Value{}
	}
	m := v.data.members[int(n.childStart)+i]
	child := v.data.nodes[m.index]
	return m.name, int(m.keyStart), int(m.keyEnd), int(child.start), int(child.end), Value{v.data, int(m.index)}
}

func (v Value) Lookup(name string) (Value, bool) {
	if v.data == nil {
		return Value{}, false
	}
	n := v.data.nodes[v.index]
	if n.kind != Object {
		return Value{}, false
	}
	entries := v.data.members[n.childStart : n.childStart+n.childLen]
	for _, entry := range slices.Backward(entries) {
		if entry.name == name {
			return Value{v.data, int(entry.index)}, true
		}
	}
	return Value{}, false
}

func (v Value) Elements() []Value {
	if v.data == nil {
		return nil
	}
	n := v.data.nodes[v.index]
	if n.kind != Array {
		return nil
	}
	indices := v.data.elements[n.childStart : n.childStart+n.childLen]
	out := make([]Value, len(indices))
	for i, index := range indices {
		out[i] = Value{v.data, int(index)}
	}
	return out
}

func (v Value) Members() []Member {
	if v.data == nil {
		return nil
	}
	n := v.data.nodes[v.index]
	if n.kind != Object {
		return nil
	}
	entries := v.data.members[n.childStart : n.childStart+n.childLen]
	out := make([]Member, len(entries))
	for i, m := range entries {
		out[i] = Member{m.name, Value{v.data, int(m.index)}}
	}
	return out
}

// Fields is a compatibility copy. Codecs may rewrite it without changing source.
func (d Document) Fields() map[string]json.RawMessage { return d.FieldsWithout() }

func (d Document) FieldsWithout(names ...string) map[string]json.RawMessage {
	if d.Root().Kind() != Object {
		return nil
	}
	root := d.data.nodes[0]
	entries := d.data.members[root.childStart : root.childStart+root.childLen]
	out := make(map[string]json.RawMessage, len(entries))
	for _, m := range entries {
		if !slices.Contains(names, m.name) {
			out[m.name] = Value{d.data, int(m.index)}.Bytes()
		}
	}
	return out
}

func Pointer(parent, name string) string {
	if strings.IndexByte(name, '~') < 0 && strings.IndexByte(name, '/') < 0 {
		return parent + "/" + name
	}
	return parent + "/" + strings.ReplaceAll(strings.ReplaceAll(name, "~", "~0"), "/", "~1")
}

func (d Document) Lookup(pointer string) (Value, bool) {
	v := d.Root()
	if pointer == "" {
		return v, d.Valid()
	}
	if !d.Valid() || pointer[0] != '/' {
		return Value{}, false
	}
	rest := pointer[1:]
	for {
		part := rest
		more := false
		if slash := strings.IndexByte(rest, '/'); slash >= 0 {
			part = rest[:slash]
			rest = rest[slash+1:]
			more = true
		}
		name, ok := unescapeSegment(part)
		if !ok {
			return Value{}, false
		}
		if v.Kind() == Array {
			next, valid := arrayLookup(v, name)
			if !valid {
				return Value{}, false
			}
			v = next
		} else {
			var found bool
			v, found = v.Lookup(name)
			if !found {
				return Value{}, false
			}
		}
		if !more {
			return v, true
		}
	}
}

func unescapeSegment(part string) (string, bool) {
	if strings.IndexByte(part, '~') < 0 {
		return part, true
	}
	var b strings.Builder
	b.Grow(len(part))
	for i := 0; i < len(part); i++ {
		if part[i] != '~' {
			b.WriteByte(part[i])
			continue
		}
		i++
		if i >= len(part) || part[i] != '0' && part[i] != '1' {
			return "", false
		}
		if part[i] == '0' {
			b.WriteByte('~')
		} else {
			b.WriteByte('/')
		}
	}
	return b.String(), true
}

func arrayLookup(v Value, name string) (Value, bool) {
	if name == "" || len(name) > 1 && name[0] == '0' {
		return Value{}, false
	}
	for i := 0; i < len(name); i++ {
		if name[i] < '0' || name[i] > '9' {
			return Value{}, false
		}
	}
	i, err := strconv.Atoi(name)
	n := v.data.nodes[v.index]
	if err != nil || i < 0 || i >= int(n.childLen) {
		return Value{}, false
	}
	return Value{v.data, int(v.data.elements[int(n.childStart)+i])}, true
}
