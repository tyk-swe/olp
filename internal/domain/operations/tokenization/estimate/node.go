package estimate

import (
	"encoding/json"

	"github.com/tyk-swe/olp/internal/domain/oif"
)

type node struct {
	value oif.Value
	raw   json.RawMessage
}

type object struct {
	value   oif.Value
	members map[string]json.RawMessage
}

func valueNode(v oif.Value) node        { return node{value: v} }
func rawNode(raw json.RawMessage) node  { return node{raw: raw} }
func (n node) present() bool            { return n.value.Kind() != oif.Absent || len(n.raw) > 0 }

func (n node) isNull() bool {
	if n.value.Kind() != oif.Absent {
		return n.value.Kind() == oif.Null
	}
	return string(n.raw) == "null"
}

func (n node) source() string {
	if n.value.Kind() != oif.Absent {
		return n.value.Raw()
	}
	return string(n.raw)
}

func (n node) bytes() json.RawMessage {
	if n.value.Kind() != oif.Absent {
		return n.value.Bytes()
	}
	return n.raw
}

func (n node) text() (text string, view, ok bool) {
	if n.value.Kind() != oif.Absent {
		if n.value.Kind() == oif.Null {
			return "", false, true
		}
		text, ok = n.value.Chars()
		return text, ok, ok
	}
	text, ok = textOf(n.raw)
	return text, false, ok
}

func (n node) array() ([]node, bool) {
	if n.value.Kind() != oif.Absent {
		switch n.value.Kind() {
		case oif.Null:
			return nil, true
		case oif.Array:
			nElems := n.value.Len()
			items := make([]node, nElems)
			for i := range nElems {
				items[i] = valueNode(n.value.Elem(i))
			}
			return items, true
		}
		return nil, false
	}
	if len(n.raw) == 0 {
		return nil, false
	}
	var raws []json.RawMessage
	if json.Unmarshal(n.raw, &raws) != nil {
		return nil, false
	}
	items := make([]node, len(raws))
	for i, raw := range raws {
		items[i] = rawNode(raw)
	}
	return items, true
}

func (n node) elements() []node {
	items, _ := n.array()
	return items
}

func (n node) object() object {
	if n.value.Kind() != oif.Absent {
		if n.value.Kind() == oif.Object {
			return object{value: n.value}
		}
		return object{}
	}
	return object{members: jsonObject(n.raw)}
}

func (o object) exists() bool { return o.value.Kind() == oif.Object || o.members != nil }

func (o object) get(name string) node {
	if o.value.Kind() == oif.Object {
		v, _ := o.value.Lookup(name)
		return valueNode(v)
	}
	return rawNode(o.members[name])
}

func (n node) compactDocumentRaw() (string, bool) {
	if n.value.Kind() == oif.Absent {
		return "", false
	}
	raw := n.value.Raw()
	if !isCompactJSONString(raw) {
		return "", false
	}
	return raw, true
}

func isCompactJSONString(s string) bool {
	inStr := false
	escaped := false
	for i := range len(s) {
		c := s[i]
		if inStr {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case ' ', '\t', '\r', '\n':
			return false
		}
	}
	return true
}

func isCompactJSONBytes(b []byte) bool {
	inStr := false
	escaped := false
	for _, c := range b {
		if inStr {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case ' ', '\t', '\r', '\n':
			return false
		}
	}
	return true
}
