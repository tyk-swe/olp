use std::collections::HashMap;
use std::sync::Arc;

use super::change::Change;
use super::document::{
    DocumentInner, Kind, Limits, MemberSlot, Node, OifDocument, SourceError, Span, parse_json_str,
    pointer, unescape_segment,
};
use super::envelope::OifError;
use super::value::Value;

struct ParsedChange {
    change: Change,
    doc: OifDocument,
}

struct IndexedChanges {
    by_path: HashMap<String, ParsedChange>,
    paths: Vec<String>,
    extra_bytes: usize,
    extra_nodes: usize,
}

pub fn apply(source: &OifDocument, changes: &[Change]) -> Result<OifDocument, OifError> {
    apply_mode(source, changes, false)
}

pub fn apply_sorted(source: &OifDocument, changes: &[Change]) -> Result<OifDocument, OifError> {
    apply_mode(source, changes, true)
}

fn apply_mode(
    source: &OifDocument,
    changes: &[Change],
    sort_root: bool,
) -> Result<OifDocument, OifError> {
    if !source.is_valid() {
        return Err(OifError::InvalidOverlay("missing source"));
    }
    if changes.is_empty() && !sort_root {
        return Ok(source.clone());
    }
    let indexed = if changes.is_empty() {
        IndexedChanges {
            by_path: HashMap::new(),
            paths: Vec::new(),
            extra_bytes: 0,
            extra_nodes: 0,
        }
    } else {
        index_parsed_changes(source, changes)?
    };
    if let Some(root) = indexed.by_path.get("") {
        if sort_root && root.doc.root().kind() == Kind::Object {
            return apply_mode(&root.doc, &[], true);
        }
        return Ok(root.doc.clone());
    }
    let limits = source.limits();
    let src_nodes = source.node_count();
    let mut patcher = Patcher {
        limits,
        by_path: indexed.by_path,
        paths: indexed.paths,
        sort_root,
        raw: String::with_capacity(
            limits.max_bytes.min(
                source
                    .len()
                    .saturating_add(indexed.extra_bytes)
                    .saturating_add(changes.len() * 16),
            ),
        ),
        nodes: Vec::with_capacity(
            limits
                .max_nodes
                .min(src_nodes.saturating_add(indexed.extra_nodes)),
        ),
        members: Vec::with_capacity(src_nodes.saturating_add(changes.len())),
        elements: Vec::new(),
    };
    patcher.patch(&source.root(), "", 0)?;
    if patcher.raw.len() > limits.max_bytes {
        return Err(OifError::Source(SourceError::new("byte_limit", 0)));
    }
    Ok(OifDocument::from_inner(DocumentInner {
        raw: patcher.raw,
        nodes: patcher.nodes,
        members: patcher.members,
        elements: patcher.elements,
        limits,
    }))
}

fn index_parsed_changes(
    source: &OifDocument,
    changes: &[Change],
) -> Result<IndexedChanges, OifError> {
    let limits = source.limits();
    if changes.len() > limits.max_nodes {
        return Err(OifError::InvalidOverlay("overlay exceeds node limit"));
    }
    let mut replacement_bytes: usize = 0;
    let mut extra_nodes: usize = 0;
    let mut by_path: HashMap<String, ParsedChange> = HashMap::with_capacity(changes.len());
    for c in changes {
        if c.value.len() > limits.max_bytes.saturating_sub(replacement_bytes) {
            return Err(OifError::InvalidOverlay("overlay exceeds byte limit"));
        }
        replacement_bytes += c.value.len();
        if c.reason.is_empty() {
            return Err(OifError::InvalidOverlay("overlay requires provenance"));
        }
        if by_path.contains_key(&c.pointer) {
            return Err(OifError::InvalidOverlay("duplicate overlay path"));
        }
        validate_change_target(source, c)?;
        let doc = if c.remove {
            OifDocument::default()
        } else {
            let parsed = parse_json_str(&c.value, limits)?;
            extra_nodes += parsed.node_count();
            parsed
        };
        by_path.insert(
            c.pointer.clone(),
            ParsedChange {
                change: c.clone(),
                doc,
            },
        );
    }
    let mut paths: Vec<String> = by_path.keys().cloned().collect();
    paths.sort();
    for path in &paths {
        let mut cursor = path.as_str();
        while let Some(idx) = cursor.rfind('/') {
            let ancestor = &cursor[..idx];
            if by_path.contains_key(ancestor) {
                return Err(OifError::InvalidOverlay("overlapping overlay paths"));
            }
            cursor = ancestor;
        }
    }
    Ok(IndexedChanges {
        by_path,
        paths,
        extra_bytes: replacement_bytes,
        extra_nodes,
    })
}

fn validate_change_target(source: &OifDocument, c: &Change) -> Result<(), OifError> {
    if c.pointer.is_empty() {
        if c.remove {
            return Err(OifError::InvalidOverlay("cannot remove document"));
        }
        return Ok(());
    }
    let Some(slash) = c.pointer.rfind('/') else {
        return Err(OifError::InvalidOverlay("invalid overlay pointer"));
    };
    let parent = source
        .lookup(&c.pointer[..slash])
        .ok_or(OifError::InvalidOverlay("overlay parent does not exist"))?;
    let exists = source.lookup(&c.pointer).is_some();
    if parent.kind() != Kind::Object && (parent.kind() != Kind::Array || !exists || c.remove) {
        return Err(OifError::InvalidOverlay(
            "overlay would change array structure",
        ));
    }
    if c.remove && !exists {
        return Err(OifError::InvalidOverlay("overlay removal does not exist"));
    }
    unescape_segment(&c.pointer[slash + 1..])
        .ok_or(OifError::InvalidOverlay("invalid JSON pointer escape"))?;
    Ok(())
}

struct Patcher {
    limits: Limits,
    by_path: HashMap<String, ParsedChange>,
    paths: Vec<String>,
    sort_root: bool,
    raw: String,
    nodes: Vec<Node>,
    members: Vec<MemberSlot>,
    elements: Vec<u32>,
}

struct ObjectPatchEntry {
    name: String,
    child_path: String,
    existing_key_span: Option<Span>,
    existing_index: Option<usize>,
}

impl Patcher {
    fn reserve(&mut self) -> Result<u32, OifError> {
        if self.nodes.len() >= self.limits.max_nodes {
            return Err(OifError::Source(SourceError::new("node_limit", 0)));
        }
        let idx = u32::try_from(self.nodes.len())
            .map_err(|_| OifError::Source(SourceError::new("node_limit", 0)))?;
        self.nodes.push(Node {
            span: Span::new(0, 0),
            child_start: 0,
            child_len: 0,
            kind: Kind::Absent,
        });
        Ok(idx)
    }

    fn has_descendant(&self, path: &str) -> bool {
        let prefix = format!("{path}/");
        self.paths.iter().any(|p| p.starts_with(&prefix))
    }

    fn patch(&mut self, value: &Value, path: &str, depth: usize) -> Result<u32, OifError> {
        if let Some(pc) = self.by_path.get(path) {
            let base = self.raw.len();
            self.raw.push_str(&pc.change.value);
            if self.raw.len() > self.limits.max_bytes {
                return Err(OifError::Source(SourceError::new("byte_limit", 0)));
            }
            let replacement_inner = pc
                .doc
                .inner
                .clone()
                .ok_or(OifError::InvalidOverlay("missing replacement document"))?;
            return self.copy_subtree(&replacement_inner, 0, base, 0, depth);
        }
        let needs_root_sort = self.sort_root && depth == 0 && value.kind() == Kind::Object;
        if !(self.has_descendant(path) || needs_root_sort) {
            let inner = value
                .inner
                .clone()
                .ok_or(OifError::InvalidOverlay("missing source"))?;
            let node = &inner.nodes[value.index];
            let base = self.raw.len();
            self.raw
                .push_str(&inner.raw[node.span.start()..node.span.end()]);
            if self.raw.len() > self.limits.max_bytes {
                return Err(OifError::Source(SourceError::new("byte_limit", 0)));
            }
            return self.copy_subtree(&inner, value.index, base, node.span.start(), depth);
        }
        if depth > self.limits.max_depth {
            return Err(OifError::Source(SourceError::new("depth_limit", 0)));
        }
        if value.kind() == Kind::Array {
            return self.patch_array(value, path, depth);
        }
        self.patch_object(value, path, depth, self.sort_root && depth == 0)
    }

    fn patch_array(&mut self, value: &Value, path: &str, depth: usize) -> Result<u32, OifError> {
        let index = self.reserve()?;
        let start = self.raw.len();
        self.raw.push('[');
        let elems = value.elements();
        let mut child_indices = Vec::with_capacity(elems.len());
        for (i, elem) in elems.iter().enumerate() {
            if i > 0 {
                self.raw.push(',');
            }
            let child_path = pointer(path, &i.to_string());
            let next = self.patch(elem, &child_path, depth + 1)?;
            child_indices.push(next);
        }
        self.raw.push(']');
        let child_start = u32::try_from(self.elements.len())
            .map_err(|_| OifError::Source(SourceError::new("node_limit", 0)))?;
        let child_len = u32::try_from(child_indices.len())
            .map_err(|_| OifError::Source(SourceError::new("node_limit", 0)))?;
        self.elements.extend(child_indices);
        self.nodes[index as usize] = Node {
            span: Span::new(start, self.raw.len()),
            child_start,
            child_len,
            kind: Kind::Array,
        };
        Ok(index)
    }

    fn patch_object(
        &mut self,
        value: &Value,
        path: &str,
        depth: usize,
        sorted: bool,
    ) -> Result<u32, OifError> {
        let index = self.reserve()?;
        let inner = value
            .inner
            .clone()
            .ok_or(OifError::InvalidOverlay("missing source"))?;
        let entries = self.object_entries(value, &inner, path, sorted);
        let start = self.raw.len();
        self.raw.push('{');
        let mut out_members = Vec::with_capacity(entries.len());
        for (i, entry) in entries.into_iter().enumerate() {
            if i > 0 {
                self.raw.push(',');
            }
            let key_start = self.raw.len();
            if let Some(span) = entry.existing_key_span {
                self.raw.push_str(&inner.raw[span.start()..span.end()]);
            } else {
                append_json_key(&mut self.raw, &entry.name);
            }
            let key_end = self.raw.len();
            self.raw.push(':');
            let child_val = entry
                .existing_index
                .map_or_else(Value::default, |idx| Value {
                    inner: Some(Arc::clone(&inner)),
                    index: idx,
                });
            let child_idx = self.patch(&child_val, &entry.child_path, depth + 1)?;
            out_members.push(MemberSlot {
                name: entry.name,
                key_span: Span::new(key_start, key_end),
                index: child_idx,
            });
        }
        self.raw.push('}');
        let child_start = u32::try_from(self.members.len())
            .map_err(|_| OifError::Source(SourceError::new("node_limit", 0)))?;
        let child_len = u32::try_from(out_members.len())
            .map_err(|_| OifError::Source(SourceError::new("node_limit", 0)))?;
        self.members.extend(out_members);
        self.nodes[index as usize] = Node {
            span: Span::new(start, self.raw.len()),
            child_start,
            child_len,
            kind: Kind::Object,
        };
        Ok(index)
    }

    fn object_entries(
        &self,
        value: &Value,
        inner: &DocumentInner,
        path: &str,
        sorted: bool,
    ) -> Vec<ObjectPatchEntry> {
        let src_node = &inner.nodes[value.index];
        let start = src_node.child_start as usize;
        let end = start + src_node.child_len as usize;
        let mut entries = Vec::with_capacity((end - start) + self.paths.len());
        for m in &inner.members[start..end] {
            let child_path = pointer(path, &m.name);
            if self
                .by_path
                .get(&child_path)
                .is_some_and(|pc| pc.change.remove)
            {
                continue;
            }
            entries.push(ObjectPatchEntry {
                name: m.name.clone(),
                child_path,
                existing_key_span: Some(m.key_span.clone()),
                existing_index: Some(m.index as usize),
            });
        }
        let prefix = format!("{path}/");
        for candidate in &self.paths {
            let Some(rest) = candidate.strip_prefix(&prefix) else {
                continue;
            };
            if rest.contains('/') {
                continue;
            }
            let Some(name) = unescape_segment(rest) else {
                continue;
            };
            if value.lookup(name.as_ref()).is_some() {
                continue;
            }
            entries.push(ObjectPatchEntry {
                name: name.into_owned(),
                child_path: candidate.clone(),
                existing_key_span: None,
                existing_index: None,
            });
        }
        if sorted {
            entries.sort_by(|a, b| a.name.cmp(&b.name));
        }
        entries
    }

    fn copy_subtree(
        &mut self,
        src: &Arc<DocumentInner>,
        src_idx: usize,
        dst_base: usize,
        src_base: usize,
        depth: usize,
    ) -> Result<u32, OifError> {
        if depth > self.limits.max_depth {
            return Err(OifError::Source(SourceError::new("depth_limit", 0)));
        }
        let dst_idx = self.reserve()?;
        let n = &src.nodes[src_idx];
        let remap = |pos: usize| dst_base + (pos - src_base);
        let span = Span::new(remap(n.span.start()), remap(n.span.end()));
        let mut child_start = 0u32;
        let mut child_len = 0u32;
        match n.kind {
            Kind::Object if n.child_len > 0 => {
                let start = n.child_start as usize;
                let end = start + n.child_len as usize;
                let mut out = Vec::with_capacity(end - start);
                for m in &src.members[start..end] {
                    let child =
                        self.copy_subtree(src, m.index as usize, dst_base, src_base, depth + 1)?;
                    out.push(MemberSlot {
                        name: m.name.clone(),
                        key_span: Span::new(remap(m.key_span.start()), remap(m.key_span.end())),
                        index: child,
                    });
                }
                child_start = u32::try_from(self.members.len())
                    .map_err(|_| OifError::Source(SourceError::new("node_limit", 0)))?;
                child_len = u32::try_from(out.len())
                    .map_err(|_| OifError::Source(SourceError::new("node_limit", 0)))?;
                self.members.extend(out);
            }
            Kind::Array if n.child_len > 0 => {
                let start = n.child_start as usize;
                let end = start + n.child_len as usize;
                let mut out = Vec::with_capacity(end - start);
                for &elem_idx in &src.elements[start..end] {
                    let child =
                        self.copy_subtree(src, elem_idx as usize, dst_base, src_base, depth + 1)?;
                    out.push(child);
                }
                child_start = u32::try_from(self.elements.len())
                    .map_err(|_| OifError::Source(SourceError::new("node_limit", 0)))?;
                child_len = u32::try_from(out.len())
                    .map_err(|_| OifError::Source(SourceError::new("node_limit", 0)))?;
                self.elements.extend(out);
            }
            _ => {}
        }
        self.nodes[dst_idx as usize] = Node {
            span,
            child_start,
            child_len,
            kind: n.kind,
        };
        Ok(dst_idx)
    }
}

fn append_json_key(out: &mut String, name: &str) {
    if name
        .bytes()
        .all(|b| (0x20..0x80).contains(&b) && b != b'"' && b != b'\\')
    {
        out.push('"');
        out.push_str(name);
        out.push('"');
        return;
    }
    if let Ok(encoded) = serde_json::to_string(name) {
        out.push_str(&encoded);
    }
}
