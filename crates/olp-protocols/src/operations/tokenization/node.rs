use std::collections::BTreeMap;

use olp_domain::oif::{Kind, Value};
use serde_json::value::RawValue;

#[derive(Clone)]
pub(crate) enum Node {
    Absent,
    Value(Value),
    Raw(String),
}

#[derive(Clone)]
pub(crate) enum Obj {
    None,
    Value(Value),
    Map(BTreeMap<String, String>),
}

impl Node {
    pub(crate) fn from_value(v: Option<Value>) -> Self {
        match v {
            Some(val) if val.kind() != Kind::Absent => Self::Value(val),
            _ => Self::Absent,
        }
    }

    pub(crate) fn from_raw(raw: Option<String>) -> Self {
        match raw {
            Some(s) if !s.is_empty() => Self::Raw(s),
            _ => Self::Absent,
        }
    }

    pub(crate) fn present(&self) -> bool {
        !matches!(self, Self::Absent)
    }

    pub(crate) fn is_null(&self) -> bool {
        match self {
            Self::Absent => false,
            Self::Value(v) => v.kind() == Kind::Null,
            Self::Raw(r) => r == "null",
        }
    }

    pub(crate) fn source(&self) -> &str {
        match self {
            Self::Absent => "",
            Self::Value(v) => v.raw(),
            Self::Raw(r) => r.as_str(),
        }
    }

    pub(crate) fn text(&self) -> Option<String> {
        match self {
            Self::Absent => None,
            Self::Value(v) => {
                if v.kind() == Kind::Null {
                    return Some(String::new());
                }
                v.text()
            }
            Self::Raw(r) => serde_json::from_str::<String>(r).ok(),
        }
    }

    pub(crate) fn array(&self) -> Option<Vec<Self>> {
        match self {
            Self::Absent => None,
            Self::Value(v) => match v.kind() {
                Kind::Null => Some(Vec::new()),
                Kind::Array => Some(v.elements().into_iter().map(Self::Value).collect()),
                _ => None,
            },
            Self::Raw(r) => {
                let raws = serde_json::from_str::<Vec<Box<RawValue>>>(r).ok()?;
                Some(
                    raws.into_iter()
                        .map(|rv| Self::Raw(rv.get().to_owned()))
                        .collect(),
                )
            }
        }
    }

    pub(crate) fn elements(&self) -> Vec<Self> {
        self.array().unwrap_or_default()
    }

    pub(crate) fn object(&self) -> Obj {
        match self {
            Self::Absent => Obj::None,
            Self::Value(v) => {
                if v.kind() == Kind::Object {
                    Obj::Value(v.clone())
                } else {
                    Obj::None
                }
            }
            Self::Raw(r) => json_object(r).map_or(Obj::None, Obj::Map),
        }
    }

    pub(crate) fn compact_document_raw(&self) -> Option<&str> {
        match self {
            Self::Value(v) if is_compact_json(v.raw()) => Some(v.raw()),
            _ => None,
        }
    }
}

impl Obj {
    pub(crate) fn exists(&self) -> bool {
        !matches!(self, Self::None)
    }

    pub(crate) fn get(&self, name: &str) -> Node {
        match self {
            Self::None => Node::Absent,
            Self::Value(v) => Node::from_value(v.lookup(name)),
            Self::Map(m) => Node::from_raw(m.get(name).cloned()),
        }
    }
}

fn is_compact_json(s: &str) -> bool {
    let mut in_str = false;
    let mut escaped = false;
    for b in s.bytes() {
        if in_str {
            if escaped {
                escaped = false;
            } else if b == b'\\' {
                escaped = true;
            } else if b == b'"' {
                in_str = false;
            }
            continue;
        }
        match b {
            b'"' => in_str = true,
            b' ' | b'\t' | b'\r' | b'\n' => return false,
            _ => {}
        }
    }
    true
}

pub fn schema_text(raw: &str) -> String {
    if raw.is_empty() {
        return String::new();
    }
    if is_compact_json(raw) && serde_json::from_str::<serde::de::IgnoredAny>(raw).is_ok() {
        return raw.to_owned();
    }
    serde_json::from_str::<serde_json::Value>(raw)
        .and_then(|v| serde_json::to_string(&v))
        .unwrap_or_default()
}

pub(crate) fn json_object(raw: &str) -> Option<BTreeMap<String, String>> {
    if raw.is_empty() {
        return None;
    }
    let parsed = serde_json::from_str::<BTreeMap<String, Box<RawValue>>>(raw).ok()?;
    Some(
        parsed
            .into_iter()
            .map(|(k, v)| (k, v.get().to_owned()))
            .collect(),
    )
}

pub(crate) fn integer_value(raw: Option<&str>) -> Option<i64> {
    let raw = raw?;
    if raw.is_empty() {
        return None;
    }
    serde_json::from_str::<Option<i64>>(raw).ok().flatten()
}
