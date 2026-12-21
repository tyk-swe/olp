package oif

import (
	"math/bits"
	"strconv"
	"unicode/utf8"
)

func (p *parser) hex() (uint64, error) {
	if len(p.raw)-p.at < 4 {
		return 0, p.fail("invalid_unicode_escape")
	}
	n, err := strconv.ParseUint(p.raw[p.at:p.at+4], 16, 16)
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
		if mask := ((w-ones*0x20)&^w | (quote-ones)&^quote | (slash-ones)&^slash) & highs; mask != 0 {
			return i + bits.TrailingZeros64(mask)>>3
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
		if mask := (w | (w - ones*0x20) | ((quote - ones) &^ quote) | ((slash - ones) &^ slash)) & highs; mask != 0 {
			return i + bits.TrailingZeros64(mask)>>3
		}
	}
	for ; i < len(s); i++ {
		if c := s[i]; c == '"' || c == '\\' || c < 0x20 || c >= utf8.RuneSelf {
			break
		}
	}
	return i
}

func (p *parser) string() (bool, error) {
	if !p.take('"') {
		return false, p.fail("expected_string")
	}
	raw := p.raw
	escaped := false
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
				return false, p.fail("invalid_utf8")
			}
			p.at += size
			continue
		}
		p.at++
		if c == '"' {
			return escaped, nil
		}
		if c < 0x20 {
			return false, p.fail("string_control_character")
		}
		if c != '\\' {
			continue
		}
		escaped = true
		if err := p.escape(); err != nil {
			return false, err
		}
	}
	return false, p.fail("unterminated_string")
}

func (p *parser) escape() error {
	if p.at >= len(p.raw) {
		return p.fail("invalid_escape")
	}
	c := p.raw[p.at]
	p.at++
	switch c {
	case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
		return nil
	case 'u':
		n, err := p.hex()
		if err != nil {
			return err
		}
		if n >= 0xD800 && n <= 0xDBFF && p.at+6 <= len(p.raw) && p.raw[p.at] == '\\' && p.raw[p.at+1] == 'u' {
			saved := p.at
			p.at += 2
			low, err := p.hex()
			if err != nil || low < 0xDC00 || low > 0xDFFF {
				p.at = saved
			}
		}
		return nil
	default:
		return p.fail("invalid_escape")
	}
}
