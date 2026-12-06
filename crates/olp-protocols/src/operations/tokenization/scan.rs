use std::sync::OnceLock;

use regex::Regex;

use super::vocab::{TokenizerError, Vocab};

const O200K_RANKS: &[u8] = include_bytes!("ranks/o200k_base.bin");
const CL100K_RANKS: &[u8] = include_bytes!("ranks/cl100k_base.bin");

const C_UPPER: u8 = 1 << 0;
const C_LOWER: u8 = 1 << 1;
const C_LETTER: u8 = 1 << 2;
const C_NUMBER: u8 = 1 << 3;
const C_SPACE: u8 = 1 << 4;

struct ClassTable {
    ascii: [u8; 128],
    index: Box<[u16; 0x1100]>,
    blocks: Vec<[u8; 256]>,
}

impl ClassTable {
    fn build() -> Self {
        let mut table = Self {
            ascii: [0; 128],
            index: Box::new([0; 0x1100]),
            blocks: vec![[0; 256]],
        };
        let mut all_chars = String::with_capacity(4_400_000);
        for cp in 0u32..=0x0010_FFFF {
            if let Some(ch) = char::from_u32(cp) {
                all_chars.push(ch);
            }
        }
        let specs: [(&str, u8); 6] = [
            (r"[\p{Lu}\p{Lt}]+", C_UPPER | C_LETTER),
            (r"\p{Ll}+", C_LOWER | C_LETTER),
            (r"[\p{Lm}\p{Lo}]+", C_UPPER | C_LOWER | C_LETTER),
            (r"\p{M}+", C_UPPER | C_LOWER),
            (r"\p{N}+", C_NUMBER),
            (r"\p{White_Space}+", C_SPACE),
        ];
        for (pattern, bits) in specs {
            if let Ok(re) = Regex::new(pattern) {
                for matched in re.find_iter(&all_chars) {
                    for ch in matched.as_str().chars() {
                        table.set(ch, bits);
                    }
                }
            }
        }
        for cp in 0u32..128 {
            if let Some(ch) = char::from_u32(cp) {
                table.ascii[cp as usize] = table.class(ch);
            }
        }
        table
    }

    fn set(&mut self, ch: char, bits: u8) {
        let cp = ch as usize;
        let page = cp >> 8;
        let mut block = self.index[page];
        if block == 0 {
            self.blocks.push([0; 256]);
            block = u16::try_from(self.blocks.len() - 1).unwrap_or(0);
            self.index[page] = block;
        }
        self.blocks[usize::from(block)][cp & 0xff] |= bits;
    }

    #[inline]
    fn class(&self, ch: char) -> u8 {
        let cp = ch as usize;
        let b = usize::from(self.index[cp >> 8]);
        self.blocks[b][cp & 0xff]
    }

    #[inline]
    fn look(&self, s: &str, i: usize) -> (u8, usize) {
        let b = s.as_bytes()[i];
        if b < 0x80 {
            return (self.ascii[usize::from(b)], 1);
        }
        self.decode(s, i)
    }

    #[inline]
    fn decode(&self, s: &str, i: usize) -> (u8, usize) {
        match s[i..].chars().next() {
            Some(ch) => (self.class(ch), ch.len_utf8()),
            None => (0, 1),
        }
    }

    fn scan_class(&self, s: &str, mut i: usize, mask: u8, matching: bool) -> usize {
        let bytes = s.as_bytes();
        while i < bytes.len() {
            let (c, w) = if bytes[i] < 0x80 {
                (self.ascii[usize::from(bytes[i])], 1)
            } else {
                self.decode(s, i)
            };
            if ((c & mask) != 0) != matching {
                break;
            }
            i += w;
        }
        i
    }

    #[inline]
    fn run(&self, s: &str, i: usize, mask: u8) -> usize {
        self.scan_class(s, i, mask, true)
    }

    #[inline]
    fn skip(&self, s: &str, i: usize, mask: u8) -> usize {
        self.scan_class(s, i, mask, false)
    }
}

fn classes() -> &'static ClassTable {
    static CLASSES: OnceLock<ClassTable> = OnceLock::new();
    CLASSES.get_or_init(ClassTable::build)
}

type ScannerFn = fn(&ClassTable, &str, usize) -> usize;

pub struct Encoding {
    name: &'static str,
    ranks: &'static [u8],
    scan: ScannerFn,
    vocab: OnceLock<Result<Vocab, TokenizerError>>,
}

pub static O200K_BASE: Encoding = Encoding {
    name: "o200k_base",
    ranks: O200K_RANKS,
    scan: scan_o200k,
    vocab: OnceLock::new(),
};

pub static CL100K_BASE: Encoding = Encoding {
    name: "cl100k_base",
    ranks: CL100K_RANKS,
    scan: scan_cl100k,
    vocab: OnceLock::new(),
};

impl Encoding {
    pub const fn name(&self) -> &'static str {
        self.name
    }

    pub fn load(&self) -> Result<(), TokenizerError> {
        let _ = classes();
        match self.vocab.get_or_init(|| Vocab::from_static(self.ranks)) {
            Ok(_) => Ok(()),
            Err(err) => Err(err.clone()),
        }
    }

    fn loaded_vocab(&self) -> Result<&Vocab, TokenizerError> {
        let _ = classes();
        match self.vocab.get_or_init(|| Vocab::from_static(self.ranks)) {
            Ok(v) => Ok(v),
            Err(err) => Err(err.clone()),
        }
    }

    pub fn try_encode(&self, text: &str) -> Result<Vec<u32>, TokenizerError> {
        let vocab = self.loaded_vocab()?;
        let table = classes();
        let mut ids = Vec::new();
        let mut i = 0usize;
        while i < text.len() {
            let end = (self.scan)(table, text, i);
            vocab.encode_piece(&text.as_bytes()[i..end], &mut ids);
            i = end;
        }
        Ok(ids)
    }

    pub fn encode(&self, text: &str) -> Vec<u32> {
        self.try_encode(text).unwrap_or_default()
    }

    pub fn try_count(&self, text: &str) -> Result<usize, TokenizerError> {
        let (n, _) = self.count_prefix(text, text.len())?;
        Ok(n)
    }

    pub fn count(&self, text: &str) -> usize {
        self.try_count(text).unwrap_or(0)
    }

    pub(crate) fn count_prefix(
        &self,
        text: &str,
        limit: usize,
    ) -> Result<(usize, usize), TokenizerError> {
        let vocab = self.loaded_vocab()?;
        let table = classes();
        let mut tokens = 0usize;
        let mut covered = 0usize;
        while covered < text.len() {
            let end = (self.scan)(table, text, covered);
            if end > limit {
                break;
            }
            tokens += vocab.count_piece(&text.as_bytes()[covered..end]);
            covered = end;
        }
        Ok((tokens, covered))
    }
}

pub fn preload() -> Result<(), TokenizerError> {
    O200K_BASE.load()?;
    CL100K_BASE.load()?;
    Ok(())
}

pub fn encoding_by_name(name: &str) -> Option<&'static Encoding> {
    match name {
        "o200k_base" => Some(&O200K_BASE),
        "cl100k_base" => Some(&CL100K_BASE),
        _ => None,
    }
}

fn contraction(s: &[u8]) -> usize {
    let Some(&first) = s.first() else {
        return 0;
    };
    match first {
        b's' | b'S' | b'd' | b'D' | b'm' | b'M' | b't' | b'T' => 1,
        b'l' | b'L' if matches!(s.get(1), Some(b'l' | b'L')) => 2,
        b'v' | b'V' | b'r' | b'R' if matches!(s.get(1), Some(b'e' | b'E')) => 2,
        0xC5 if matches!(s.get(1), Some(0xBF)) => 2,
        _ => 0,
    }
}

fn punctuation_end(t: &ClassTable, s: &str, i: usize) -> Option<usize> {
    let j = if s.as_bytes()[i] == b' ' { i + 1 } else { i };
    let end = t.skip(s, j, C_SPACE | C_LETTER | C_NUMBER);
    if end == j { None } else { Some(end) }
}

fn whitespace(table: &ClassTable, text: &str, start: usize, at_end: bool) -> usize {
    let bytes = text.as_bytes();
    let mut pos = start;
    let mut line_break: Option<usize> = None;
    let mut last = start;
    while pos < bytes.len() {
        let (class, width) = if bytes[pos] < 0x80 {
            (table.ascii[usize::from(bytes[pos])], 1)
        } else {
            table.decode(text, pos)
        };
        if (class & C_SPACE) == 0 {
            break;
        }
        if matches!(bytes[pos], b'\n' | b'\r') {
            line_break = Some(pos + 1);
        }
        last = pos;
        pos += width;
    }
    if pos == bytes.len() && at_end {
        return pos;
    }
    if let Some(lb) = line_break {
        return lb;
    }
    if pos == bytes.len() {
        return pos;
    }
    if last > start {
        return last;
    }
    pos
}

fn scan_cl100k(table: &ClassTable, text: &str, start: usize) -> usize {
    let bytes = text.as_bytes();
    let (class, width) = table.look(text, start);
    if bytes[start] == b'\'' {
        let clen = contraction(&bytes[start + 1..]);
        if clen > 0 {
            return start + 1 + clen;
        }
    }
    let next_pos = if (class & (C_LETTER | C_NUMBER)) == 0 && !matches!(bytes[start], b'\r' | b'\n')
    {
        start + width
    } else {
        start
    };
    if next_pos < bytes.len() && (table.look(text, next_pos).0 & C_LETTER) != 0 {
        return table.run(text, next_pos, C_LETTER);
    }
    if (class & C_NUMBER) != 0 {
        let mut end = start;
        for _ in 0..3 {
            if end >= bytes.len() {
                break;
            }
            let (digit, dw) = table.look(text, end);
            if (digit & C_NUMBER) == 0 {
                break;
            }
            end += dw;
        }
        return end;
    }
    if let Some(mut end) = punctuation_end(table, text, start) {
        while end < bytes.len() && matches!(bytes[end], b'\n' | b'\r') {
            end += 1;
        }
        return end;
    }
    if (class & C_SPACE) != 0 {
        return whitespace(table, text, start, true);
    }
    start + width
}

fn scan_o200k(table: &ClassTable, text: &str, start: usize) -> usize {
    let bytes = text.as_bytes();
    let (class, width) = table.look(text, start);
    let prefix = (class & (C_LETTER | C_NUMBER)) == 0 && !matches!(bytes[start], b'\r' | b'\n');
    let word = (class & (C_UPPER | C_LOWER)) != 0;
    if prefix && let Some(end) = mixed_case(table, text, start + width) {
        return with_contraction(bytes, end);
    }
    if word && let Some(end) = mixed_case(table, text, start) {
        return with_contraction(bytes, end);
    }
    if prefix && let Some(end) = upper_first(table, text, start + width) {
        return with_contraction(bytes, end);
    }
    if word && let Some(end) = upper_first(table, text, start) {
        return with_contraction(bytes, end);
    }
    if (class & C_NUMBER) != 0 {
        let mut end = start;
        for _ in 0..3 {
            if end >= bytes.len() {
                break;
            }
            let (digit, dw) = table.look(text, end);
            if (digit & C_NUMBER) == 0 {
                break;
            }
            end += dw;
        }
        return end;
    }
    if let Some(mut end) = punctuation_end(table, text, start) {
        while end < bytes.len() && matches!(bytes[end], b'\n' | b'\r' | b'/') {
            end += 1;
        }
        return end;
    }
    if (class & C_SPACE) != 0 {
        return whitespace(table, text, start, false);
    }
    start + width
}

fn with_contraction(bytes: &[u8], end: usize) -> usize {
    if end < bytes.len() && bytes[end] == b'\'' {
        let clen = contraction(&bytes[end + 1..]);
        if clen > 0 {
            return end + 1 + clen;
        }
    }
    end
}

fn mixed_case(table: &ClassTable, text: &str, start: usize) -> Option<usize> {
    let bytes = text.as_bytes();
    let mut pos = start;
    let mut shared: Option<usize> = None;
    while pos < bytes.len() {
        let (class, width) = if bytes[pos] < 0x80 {
            (table.ascii[usize::from(bytes[pos])], 1)
        } else {
            table.decode(text, pos)
        };
        if (class & C_UPPER) == 0 {
            break;
        }
        pos += width;
        if (class & C_LOWER) != 0 {
            shared = Some(pos);
        }
    }
    if pos < bytes.len() && (table.look(text, pos).0 & C_LOWER) != 0 {
        return Some(table.run(text, pos, C_LOWER));
    }
    shared
}

fn upper_first(t: &ClassTable, s: &str, i: usize) -> Option<usize> {
    let e = t.run(s, i, C_UPPER);
    if e == i {
        return None;
    }
    Some(t.run(s, e, C_LOWER))
}
