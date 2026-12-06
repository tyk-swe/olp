use crate::detectors::EntityPattern;
use crate::types::MAX_WINDOW_BYTES;

const OPEN_BRACE: char = '\x7b';
const CLOSE_BRACE: char = '\x7d';

pub(crate) fn maximum_pattern_width(patterns: &[EntityPattern]) -> usize {
    let mut width = 1usize;
    for pattern in patterns {
        let w = pattern
            .width_override
            .unwrap_or_else(|| regex_max_width(pattern.re.as_str()));
        if w == 0 {
            return 0;
        }
        width = width.max(w);
    }
    width
}

fn regex_max_width(pattern: &str) -> usize {
    let chars: Vec<char> = pattern.chars().collect();
    let mut parser = WidthParser {
        chars: &chars,
        pos: 0,
        fold_case: false,
    };
    match parser.parse_alt() {
        Some(w) if parser.pos == chars.len() => w.max(1),
        _ => 0,
    }
}

struct WidthParser<'a> {
    chars: &'a [char],
    pos: usize,
    fold_case: bool,
}

impl WidthParser<'_> {
    fn parse_alt(&mut self) -> Option<usize> {
        let mut best = self.parse_concat()?;
        while self.peek() == Some('|') {
            self.pos += 1;
            let branch = self.parse_concat()?;
            best = best.max(branch);
        }
        Some(best.max(1))
    }

    fn parse_concat(&mut self) -> Option<usize> {
        let mut total = 0usize;
        while let Some(ch) = self.peek() {
            if matches!(ch, ')' | '|') {
                break;
            }
            let atom = self.parse_atom()?;
            let width = self.parse_quantifier(atom)?;
            total = total.checked_add(width)?;
            if total > MAX_WINDOW_BYTES {
                return None;
            }
        }
        Some(total.max(1))
    }

    fn parse_atom(&mut self) -> Option<usize> {
        let ch = self.next_char()?;
        match ch {
            '^' | '$' | '*' | '+' | '?' | OPEN_BRACE => None,
            '.' => Some(4),
            '[' => self.skip_class(),
            '(' => self.parse_group(),
            '\\' => self.parse_escape(),
            literal => Some(char_width(literal, self.fold_case)),
        }
    }

    fn parse_group(&mut self) -> Option<usize> {
        let prev_fold = self.fold_case;
        if self.peek() == Some('?') {
            self.pos += 1;
            let mut enable = true;
            loop {
                match self.peek()? {
                    ':' => {
                        self.pos += 1;
                        break;
                    }
                    ')' => {
                        self.pos += 1;
                        return Some(0);
                    }
                    'i' => {
                        self.fold_case = enable;
                        self.pos += 1;
                    }
                    '-' => {
                        enable = false;
                        self.pos += 1;
                    }
                    'm' | 's' | 'U' | 'x' | 'R' | 'u' => {
                        self.pos += 1;
                    }
                    'P' => {
                        self.pos += 1;
                        if self.next_char()? != '<' {
                            return None;
                        }
                        while self.next_char()? != '>' {}
                        break;
                    }
                    _ => return None,
                }
            }
        }
        let inner = self.parse_alt()?;
        if self.next_char()? != ')' {
            return None;
        }
        self.fold_case = prev_fold;
        Some(inner)
    }

    fn skip_class(&mut self) -> Option<usize> {
        if self.peek() == Some('^') {
            self.pos += 1;
        }
        let mut first = true;
        while let Some(ch) = self.next_char() {
            if ch == ']' && !first {
                return Some(4);
            }
            first = false;
            if ch == '\\' {
                self.next_char()?;
            }
        }
        None
    }

    fn parse_escape(&mut self) -> Option<usize> {
        let esc = self.next_char()?;
        match esc {
            'b' | 'B' | 'A' | 'z' => None,
            'd' | 'D' | 's' | 'S' | 'w' | 'W' => Some(4),
            'p' | 'P' => {
                if self.peek() == Some(OPEN_BRACE) {
                    while self.next_char()? != CLOSE_BRACE {}
                } else {
                    self.next_char()?;
                }
                Some(4)
            }
            'x' => {
                if self.peek() == Some(OPEN_BRACE) {
                    while self.next_char()? != CLOSE_BRACE {}
                } else {
                    self.next_char()?;
                    self.next_char()?;
                }
                Some(4)
            }
            other => Some(char_width(other, self.fold_case)),
        }
    }

    fn parse_quantifier(&mut self, atom: usize) -> Option<usize> {
        let width = match self.peek() {
            Some('*' | '+') => return None,
            Some('?') => {
                self.pos += 1;
                atom
            }
            Some(OPEN_BRACE) => {
                self.pos += 1;
                let min_rep = self.parse_number()?;
                let max_rep = if self.peek() == Some(',') {
                    self.pos += 1;
                    if self.peek() == Some(CLOSE_BRACE) {
                        return None;
                    }
                    self.parse_number()?
                } else {
                    min_rep
                };
                if self.next_char()? != CLOSE_BRACE {
                    return None;
                }
                let total = atom.checked_mul(max_rep)?;
                if total > MAX_WINDOW_BYTES {
                    return None;
                }
                total.max(1)
            }
            _ => atom,
        };
        if self.peek() == Some('?') {
            self.pos += 1;
        }
        Some(width)
    }

    fn parse_number(&mut self) -> Option<usize> {
        let start = self.pos;
        while self.peek().is_some_and(|c| c.is_ascii_digit()) {
            self.pos += 1;
        }
        if self.pos == start {
            return None;
        }
        let text: String = self.chars[start..self.pos].iter().collect();
        text.parse::<usize>().ok()
    }

    fn peek(&self) -> Option<char> {
        self.chars.get(self.pos).copied()
    }

    fn next_char(&mut self) -> Option<char> {
        let ch = self.chars.get(self.pos).copied()?;
        self.pos += 1;
        Some(ch)
    }
}

fn char_width(ch: char, fold_case: bool) -> usize {
    let mut w = ch.len_utf8();
    if fold_case {
        for c in ch.to_lowercase() {
            w = w.max(c.len_utf8());
        }
        for c in ch.to_uppercase() {
            w = w.max(c.len_utf8());
        }
    }
    w
}
