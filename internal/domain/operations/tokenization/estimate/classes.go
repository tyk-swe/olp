package estimate

import (
	"sync"
	"unicode"
	"unicode/utf8"
)

const (
	cUpper uint8 = 1 << iota
	cLower
	cLetter
	cNumber
	cSpace
)

type classTable struct {
	ascii  [utf8.RuneSelf]uint8
	index  [unicode.MaxRune>>8 + 1]uint16
	blocks [][256]uint8
}

var classes = sync.OnceValue(func() *classTable {
	t := &classTable{blocks: make([][256]uint8, 1, 768)}
	for _, c := range []struct {
		table *unicode.RangeTable
		bits  uint8
	}{
		{unicode.Lu, cUpper | cLetter},
		{unicode.Lt, cUpper | cLetter},
		{unicode.Ll, cLower | cLetter},
		{unicode.Lm, cUpper | cLower | cLetter},
		{unicode.Lo, cUpper | cLower | cLetter},
		{unicode.M, cUpper | cLower},
		{unicode.N, cNumber},
		{unicode.White_Space, cSpace},
	} {
		for _, r := range c.table.R16 {
			for cp := rune(r.Lo); cp <= rune(r.Hi); cp += rune(r.Stride) {
				t.set(cp, c.bits)
			}
		}
		for _, r := range c.table.R32 {
			for cp := rune(r.Lo); cp <= rune(r.Hi); cp += rune(r.Stride) {
				t.set(cp, c.bits)
			}
		}
	}
	for r := range t.ascii {
		t.ascii[r] = t.class(rune(r))
	}
	return t
})

func (t *classTable) set(r rune, bits uint8) {
	b := t.index[r>>8]
	if b == 0 {
		t.blocks = append(t.blocks, [256]uint8{})
		b = uint16(len(t.blocks) - 1)
		t.index[r>>8] = b
	}
	t.blocks[b][r&0xff] |= bits
}

func (t *classTable) class(r rune) uint8 {
	if uint32(r) > unicode.MaxRune {
		return 0
	}
	return t.blocks[t.index[r>>8]][r&0xff]
}

func (t *classTable) look(s string, i int) (class uint8, width int) {
	if b := s[i]; b < utf8.RuneSelf {
		return t.ascii[b], 1
	}
	return t.decode(s, i)
}

func (t *classTable) decode(s string, i int) (class uint8, width int) {
	r, width := utf8.DecodeRuneInString(s[i:])
	return t.class(r), width
}

func (t *classTable) scanClass(s string, i int, mask uint8, matching bool) int {
	for i < len(s) {
		c, w := t.ascii[s[i]&0x7f], 1
		if s[i] >= utf8.RuneSelf {
			c, w = t.decode(s, i)
		}
		if (c&mask != 0) != matching {
			break
		}
		i += w
	}
	return i
}

func (t *classTable) run(s string, i int, mask uint8) int {
	return t.scanClass(s, i, mask, true)
}

func (t *classTable) skip(s string, i int, mask uint8) int {
	return t.scanClass(s, i, mask, false)
}
