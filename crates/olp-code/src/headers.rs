use std::collections::BTreeMap;

use serde::{Deserialize, Serialize};

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct Headers(pub BTreeMap<String, Vec<String>>);

impl Headers {
    pub fn new() -> Self {
        Self(BTreeMap::new())
    }

    pub fn from_pairs<I, K, V>(pairs: I) -> Self
    where
        I: IntoIterator<Item = (K, V)>,
        K: Into<String>,
        V: Into<String>,
    {
        let mut out = Self::new();
        for (k, v) in pairs {
            out.add(k, v);
        }
        out
    }

    pub fn from_map(map: BTreeMap<String, Vec<String>>) -> Self {
        Self(map)
    }

    pub fn into_map(self) -> BTreeMap<String, Vec<String>> {
        self.0
    }

    pub fn as_map(&self) -> &BTreeMap<String, Vec<String>> {
        &self.0
    }

    pub fn as_map_mut(&mut self) -> &mut BTreeMap<String, Vec<String>> {
        &mut self.0
    }

    pub fn is_empty(&self) -> bool {
        self.0.is_empty()
    }

    pub fn len(&self) -> usize {
        self.0.len()
    }

    pub fn get(&self, name: &str) -> Option<&str> {
        if let Some(vs) = self.0.get(name)
            && let Some(first) = vs.first()
        {
            return Some(first.as_str());
        }
        for (k, vs) in &self.0 {
            if k.eq_ignore_ascii_case(name)
                && let Some(first) = vs.first()
            {
                return Some(first.as_str());
            }
        }
        None
    }

    pub fn get_trimmed(&self, name: &str) -> String {
        self.get(name)
            .map(|v| v.trim().to_owned())
            .unwrap_or_default()
    }

    pub fn single_trimmed(&self, name: &str) -> Option<String> {
        let vals = self.values(name);
        if vals.len() == 1 {
            Some(vals[0].trim().to_owned())
        } else {
            None
        }
    }

    pub fn single_raw(&self, name: &str) -> Option<String> {
        let vals = self.values(name);
        if vals.len() == 1 {
            Some(vals[0].clone())
        } else {
            None
        }
    }

    pub fn values(&self, name: &str) -> Vec<String> {
        let mut out = Vec::new();
        for (k, vs) in &self.0 {
            if k.eq_ignore_ascii_case(name) {
                out.extend(vs.iter().cloned());
            }
        }
        out
    }

    pub fn has(&self, name: &str) -> bool {
        self.0
            .iter()
            .any(|(k, vs)| k.eq_ignore_ascii_case(name) && !vs.is_empty())
    }

    pub fn set(&mut self, name: impl Into<String>, value: impl Into<String>) {
        let name = name.into();
        self.remove_ci(&name);
        self.0
            .insert(canonical_header_key(&name), vec![value.into()]);
    }

    pub fn set_exact(&mut self, name: impl Into<String>, value: impl Into<String>) {
        let name = name.into();
        self.remove_ci(&name);
        self.0.insert(name, vec![value.into()]);
    }

    pub fn add(&mut self, name: impl Into<String>, value: impl Into<String>) {
        let key = canonical_header_key(&name.into());
        self.0.entry(key).or_default().push(value.into());
    }

    pub fn remove_ci(&mut self, name: &str) {
        let keys: Vec<String> = self
            .0
            .keys()
            .filter(|k| k.eq_ignore_ascii_case(name))
            .cloned()
            .collect();
        for key in keys {
            self.0.remove(&key);
        }
    }

    pub fn iter(&self) -> impl Iterator<Item = (&String, &Vec<String>)> {
        self.0.iter()
    }
}

pub fn canonical_header_key(name: &str) -> String {
    let mut out = String::with_capacity(name.len());
    let mut upper = true;
    for b in name.bytes() {
        if upper {
            out.push(b.to_ascii_uppercase() as char);
        } else {
            out.push(b.to_ascii_lowercase() as char);
        }
        upper = b == b'-';
    }
    out
}

pub fn is_valid_header_value(value: &str) -> bool {
    value.bytes().all(|c| (c >= 32 || c == b'\t') && c != 127)
}
