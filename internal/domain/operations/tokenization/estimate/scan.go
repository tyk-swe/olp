package estimate

import "unicode/utf8"

type scanner func(t *classTable, s string, i int) int

func contraction(s string) int {
	if len(s) == 0 {
		return 0
	}
	switch s[0] {
	case 's', 'S', 'd', 'D', 'm', 'M', 't', 'T':
		return 1
	case 'l', 'L':
		if len(s) > 1 && (s[1] == 'l' || s[1] == 'L') {
			return 2
		}
	case 'v', 'V', 'r', 'R':
		if len(s) > 1 && (s[1] == 'e' || s[1] == 'E') {
			return 2
		}
	case 0xC5:
		// U+017F (LATIN SMALL LETTER LONG S) case-folds to 's'.
		if len(s) > 1 && s[1] == 0xBF {
			return 2
		}
	}
	return 0
}

func punctuationEnd(t *classTable, s string, i int) int {
	j := i
	if s[j] == ' ' {
		j++
	}
	end := t.skip(s, j, cSpace|cLetter|cNumber)
	if end == j {
		return -1
	}
	return end
}

// whitespace transcribes tiktoken's \s++$, \s*[\r\n], \s+(?!\S), \s priority
// order; atEnd selects whether end-of-input beats embedded line breaks (cl100k).
func whitespace(t *classTable, s string, i int, atEnd bool) int {
	e, lineBreak, last := i, -1, i
	for e < len(s) {
		c, w := t.ascii[s[e]&0x7f], 1
		if s[e] >= utf8.RuneSelf {
			c, w = t.decode(s, e)
		}
		if c&cSpace == 0 {
			break
		}
		if b := s[e]; b == '\n' || b == '\r' {
			lineBreak = e + 1
		}
		last = e
		e += w
	}
	switch {
	case e == len(s) && atEnd:
		return e
	case lineBreak >= 0:
		return lineBreak
	case e == len(s):
		return e
	case last > i:
		return last
	}
	return e
}

// scanNonWord handles the shared digit, punctuation, whitespace, and fallback
// branches after word matching fails. trailSlash allows trailing '/' after
// punctuation (o200k); atEnd lets end-of-input whitespace beat embedded line
// breaks (cl100k).
func scanNonWord(t *classTable, s string, i int, c uint8, w int, trailSlash, atEnd bool) int {
	if c&cNumber != 0 {
		e := i
		for n := 0; n < 3 && e < len(s); n++ {
			digit, dw := t.look(s, e)
			if digit&cNumber == 0 {
				break
			}
			e += dw
		}
		return e
	}
	if e := punctuationEnd(t, s, i); e >= 0 {
		for e < len(s) && (s[e] == '\n' || s[e] == '\r' || (trailSlash && s[e] == '/')) {
			e++
		}
		return e
	}
	if c&cSpace != 0 {
		return whitespace(t, s, i, atEnd)
	}
	return i + w
}

// scanCL100k transcribes tiktoken's cl100k_base pre-tokenizer regex:
// '(?i:[sdmt]|ll|ve|re)|[^\r\n\p{L}\p{N}]?+\p{L}++|\p{N}{1,3}+| ?[^\s\p{L}\p{N}]++[\r\n]*+|\s++$|\s*[\r\n]|\s+(?!\S)|\s
func scanCL100k(t *classTable, s string, i int) int {
	c, w := t.look(s, i)
	if s[i] == '\'' {
		if n := contraction(s[i+1:]); n > 0 {
			return i + 1 + n
		}
	}
	j := i
	if c&(cLetter|cNumber) == 0 && s[i] != '\r' && s[i] != '\n' {
		j += w
	}
	if j < len(s) {
		if next, _ := t.look(s, j); next&cLetter != 0 {
			return t.run(s, j, cLetter)
		}
	}
	return scanNonWord(t, s, i, c, w, false, true)
}

// scanO200k transcribes tiktoken's o200k_base pre-tokenizer regex; each word
// branch tries with the optional prefix first and backtracks without it because
// combining marks belong to both the prefix and word classes.
func scanO200k(t *classTable, s string, i int) int {
	c, w := t.look(s, i)
	prefix := c&(cLetter|cNumber) == 0 && s[i] != '\r' && s[i] != '\n'
	word := c&(cUpper|cLower) != 0
	if prefix {
		if e := mixedCase(t, s, i+w); e >= 0 {
			return withContraction(s, e)
		}
	}
	if word {
		if e := mixedCase(t, s, i); e >= 0 {
			return withContraction(s, e)
		}
	}
	if prefix {
		if e := upperFirst(t, s, i+w); e >= 0 {
			return withContraction(s, e)
		}
	}
	if word {
		if e := upperFirst(t, s, i); e >= 0 {
			return withContraction(s, e)
		}
	}
	return scanNonWord(t, s, i, c, w, true, false)
}

func withContraction(s string, e int) int {
	if e < len(s) && s[e] == '\'' {
		if n := contraction(s[e+1:]); n > 0 {
			return e + 1 + n
		}
	}
	return e
}

// mixedCase matches cUpper*cLower+ by greedily consuming cUpper and tracking the
// last rune shared with cLower for backtracking when no pure cLower follows.
func mixedCase(t *classTable, s string, i int) int {
	e, shared := i, -1
	for e < len(s) {
		c, w := t.ascii[s[e]&0x7f], 1
		if s[e] >= utf8.RuneSelf {
			c, w = t.decode(s, e)
		}
		if c&cUpper == 0 {
			break
		}
		e += w
		if c&cLower != 0 {
			shared = e
		}
	}
	if e < len(s) {
		if next, _ := t.look(s, e); next&cLower != 0 {
			return t.run(s, e, cLower)
		}
	}
	return shared
}

func upperFirst(t *classTable, s string, i int) int {
	e := t.run(s, i, cUpper)
	if e == i {
		return -1
	}
	return t.run(s, e, cLower)
}
