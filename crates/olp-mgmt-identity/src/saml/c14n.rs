use std::collections::{BTreeMap, BTreeSet, HashSet};

use quick_xml::events::{BytesStart, Event};
use quick_xml::{Reader, XmlVersion};
use roxmltree::{Document, Node, NodeId, ParsingOptions};

use super::types::{MAX_XML, SamlError};

const XML_NS: &str = "http://www.w3.org/XML/1998/namespace";
const MAX_XML_DEPTH: usize = 48;
const MAX_XML_NODES: usize = 16_384;
const MAX_DOM_NODES: u32 = 65_536;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum C14nMode {
    Exclusive,
    Inclusive,
}

struct XmlBoundsState {
    depth: usize,
    nodes: usize,
    roots: usize,
    seen_decl: bool,
    ids: HashSet<String>,
}

impl XmlBoundsState {
    fn new() -> Self {
        Self {
            depth: 0,
            nodes: 0,
            roots: 0,
            seen_decl: false,
            ids: HashSet::new(),
        }
    }

    fn accept_start(&mut self, el: &BytesStart<'_>, is_empty: bool) -> Result<(), SamlError> {
        if self.depth == 0 {
            self.roots += 1;
        }
        self.depth += 1;
        self.nodes += 1;
        if self.depth > MAX_XML_DEPTH || self.nodes > MAX_XML_NODES || self.roots > 1 {
            return Err(SamlError::document("XML bounds exceeded"));
        }
        for attr_res in el.attributes() {
            let attr = attr_res.map_err(|_| SamlError::document("malformed XML attribute"))?;
            let raw_key = attr.key.as_ref();
            let local = raw_key.rsplit_once(':').map_or(raw_key, |(_, name)| name);
            if matches!(local, "ID" | "Id" | "id") {
                let value = attr
                    .normalized_value(XmlVersion::Implicit1_0)
                    .map_err(|_| SamlError::document("invalid ID attribute value"))?;
                if value.is_empty() || !self.ids.insert(value.into_owned()) {
                    return Err(SamlError::document("empty or duplicate XML ID"));
                }
            }
        }
        if is_empty {
            self.depth -= 1;
        }
        Ok(())
    }

    fn accept_event(&mut self, event: &Event<'_>) -> Result<(), SamlError> {
        match event {
            Event::DocType(_) | Event::PI(_) => {
                Err(SamlError::document("XML directives and PIs are forbidden"))
            }
            Event::Decl(_) => {
                if self.nodes != 0 || self.seen_decl {
                    return Err(SamlError::document("misplaced XML declaration"));
                }
                self.seen_decl = true;
                Ok(())
            }
            Event::Start(el) => self.accept_start(el, false),
            Event::Empty(el) => self.accept_start(el, true),
            Event::End(_) => {
                self.depth = self
                    .depth
                    .checked_sub(1)
                    .ok_or_else(|| SamlError::document("unbalanced XML end tag"))?;
                Ok(())
            }
            Event::Text(text) => {
                if self.depth == 0 && !text.as_ref().bytes().all(|b| b.is_ascii_whitespace()) {
                    return Err(SamlError::document("character data outside root element"));
                }
                Ok(())
            }
            Event::CData(_) => {
                if self.depth == 0 {
                    return Err(SamlError::document("CDATA outside root element"));
                }
                Ok(())
            }
            Event::GeneralRef(entity) => {
                if self.depth == 0 {
                    return Err(SamlError::document("entity reference outside root element"));
                }
                let is_char_ref = entity.resolve_char_ref().ok().flatten().is_some();
                let is_predefined =
                    matches!(entity.as_ref(), "amp" | "lt" | "gt" | "quot" | "apos");
                if !is_char_ref && !is_predefined {
                    return Err(SamlError::document("custom XML entities are forbidden"));
                }
                Ok(())
            }
            Event::Comment(_) | Event::Eof => Ok(()),
        }
    }
}

pub fn bounded_xml(raw: &[u8]) -> Result<(), SamlError> {
    if raw.is_empty() || raw.len() > MAX_XML {
        return Err(SamlError::document("XML size out of bounds"));
    }
    let text = std::str::from_utf8(raw).map_err(|_| SamlError::document("XML is not UTF-8"))?;
    let mut reader = Reader::from_str(text);
    reader.config_mut().check_end_names = true;
    reader.config_mut().check_comments = true;

    let mut state = XmlBoundsState::new();
    loop {
        let event = reader
            .read_event()
            .map_err(|_| SamlError::document("malformed XML token stream"))?;
        if matches!(event, Event::Eof) {
            break;
        }
        state.accept_event(&event)?;
    }
    if state.depth != 0 || state.roots != 1 {
        return Err(SamlError::document(
            "XML document must have one root element",
        ));
    }
    parse_xml_document(text)?;
    Ok(())
}

pub fn parse_xml_document(text: &str) -> Result<Document<'_>, SamlError> {
    let options = ParsingOptions {
        allow_dtd: false,
        nodes_limit: MAX_DOM_NODES,
        ..ParsingOptions::default()
    };
    Document::parse_with_options(text, options)
        .map_err(|_| SamlError::document("XML well-formedness check failed"))
}

pub fn exclusive_c14n(
    node: Node<'_, '_>,
    exclude_node: Option<NodeId>,
    inclusive_prefixes: &[&str],
) -> Result<Vec<u8>, SamlError> {
    canonicalize_node(node, C14nMode::Exclusive, exclude_node, inclusive_prefixes)
}

pub fn canonicalize_node(
    node: Node<'_, '_>,
    mode: C14nMode,
    exclude_node: Option<NodeId>,
    inclusive_prefixes: &[&str],
) -> Result<Vec<u8>, SamlError> {
    if !node.is_element() {
        return Err(SamlError::document("C14N target must be an element"));
    }
    let mut rendered_ns = BTreeMap::new();
    rendered_ns.insert(String::new(), String::new());
    rendered_ns.insert("xml".to_owned(), XML_NS.to_owned());

    let inclusive_set: BTreeSet<&str> = inclusive_prefixes
        .iter()
        .map(|p| if *p == "#default" { "" } else { *p })
        .collect();

    let mut out = Vec::new();
    write_element(
        node,
        mode,
        exclude_node,
        &inclusive_set,
        &rendered_ns,
        &mut out,
    )?;
    Ok(out)
}

fn write_element(
    node: Node<'_, '_>,
    mode: C14nMode,
    exclude_node: Option<NodeId>,
    inclusive_set: &BTreeSet<&str>,
    parent_rendered: &BTreeMap<String, String>,
    out: &mut Vec<u8>,
) -> Result<(), SamlError> {
    let doc_text = node.document().input_text();
    let qname = element_qname(node, doc_text)?;
    let el_prefix = qname.split_once(':').map_or("", |(p, _)| p);

    let in_scope = collect_in_scope_namespaces(node);
    let mut attrs = collect_sorted_attributes(node, doc_text)?;
    let (ns_to_emit, next_rendered) = select_emitted_namespaces(
        mode,
        el_prefix,
        &attrs,
        inclusive_set,
        &in_scope,
        parent_rendered,
    );

    out.push(b'<');
    out.extend_from_slice(qname.as_bytes());
    for (prefix, uri) in ns_to_emit {
        if prefix.is_empty() {
            out.extend_from_slice(b" xmlns=\"");
        } else {
            out.extend_from_slice(b" xmlns:");
            out.extend_from_slice(prefix.as_bytes());
            out.extend_from_slice(b"=\"");
        }
        write_escaped_attr(out, uri);
        out.push(b'"');
    }

    attrs.sort_by(|a, b| a.ns_uri.cmp(b.ns_uri).then_with(|| a.local.cmp(b.local)));
    for attr in attrs {
        out.push(b' ');
        out.extend_from_slice(attr.qname.as_bytes());
        out.extend_from_slice(b"=\"");
        write_escaped_attr(out, attr.value);
        out.push(b'"');
    }
    out.push(b'>');

    for child in node.children() {
        if exclude_node == Some(child.id()) {
            continue;
        }
        if child.is_element() {
            write_element(
                child,
                mode,
                exclude_node,
                inclusive_set,
                &next_rendered,
                out,
            )?;
        } else if child.is_text()
            && let Some(text) = child.text()
        {
            write_escaped_text(out, text);
        }
    }

    out.extend_from_slice(b"</");
    out.extend_from_slice(qname.as_bytes());
    out.push(b'>');
    Ok(())
}

fn select_emitted_namespaces<'a>(
    mode: C14nMode,
    el_prefix: &'a str,
    attrs: &[CanonicalAttr<'a>],
    inclusive_set: &BTreeSet<&'a str>,
    in_scope: &BTreeMap<&'a str, &'a str>,
    parent_rendered: &BTreeMap<String, String>,
) -> (Vec<(&'a str, &'a str)>, BTreeMap<String, String>) {
    let mut candidate_prefixes: BTreeSet<&'a str> = BTreeSet::new();
    match mode {
        C14nMode::Exclusive => {
            candidate_prefixes.insert(el_prefix);
            for attr in attrs {
                if !attr.prefix.is_empty() {
                    candidate_prefixes.insert(attr.prefix);
                }
            }
            for &prefix in inclusive_set {
                if prefix.is_empty() || in_scope.contains_key(prefix) {
                    candidate_prefixes.insert(prefix);
                }
            }
        }
        C14nMode::Inclusive => {
            candidate_prefixes.insert("");
            for &prefix in in_scope.keys() {
                candidate_prefixes.insert(prefix);
            }
        }
    }

    let mut next_rendered = parent_rendered.clone();
    let mut ns_to_emit = Vec::new();
    for prefix in candidate_prefixes {
        if prefix == "xml" {
            continue;
        }
        let current_uri = in_scope.get(prefix).copied().unwrap_or("");
        let rendered_uri = parent_rendered.get(prefix).map_or("", String::as_str);
        if prefix.is_empty() {
            if current_uri != rendered_uri {
                ns_to_emit.push(("", current_uri));
                next_rendered.insert(String::new(), current_uri.to_owned());
            }
        } else if !current_uri.is_empty() && current_uri != rendered_uri {
            ns_to_emit.push((prefix, current_uri));
            next_rendered.insert(prefix.to_owned(), current_uri.to_owned());
        }
    }
    (ns_to_emit, next_rendered)
}

struct CanonicalAttr<'a> {
    ns_uri: &'a str,
    local: &'a str,
    prefix: &'a str,
    qname: &'a str,
    value: &'a str,
}

fn collect_in_scope_namespaces<'a>(node: Node<'a, 'a>) -> BTreeMap<&'a str, &'a str> {
    let mut map = BTreeMap::new();
    for ns in node.namespaces() {
        let prefix = ns.name().unwrap_or("");
        map.entry(prefix).or_insert(ns.uri());
    }
    map
}

fn collect_sorted_attributes<'a>(
    node: Node<'a, 'a>,
    doc_text: &'a str,
) -> Result<Vec<CanonicalAttr<'a>>, SamlError> {
    let mut attrs = Vec::new();
    for attr in node.attributes() {
        let qname = doc_text
            .get(attr.range_qname())
            .ok_or_else(|| SamlError::document("invalid attribute qname range"))?;
        let prefix = qname.split_once(':').map_or("", |(p, _)| p);
        attrs.push(CanonicalAttr {
            ns_uri: attr.namespace().unwrap_or(""),
            local: attr.name(),
            prefix,
            qname,
            value: attr.value(),
        });
    }
    Ok(attrs)
}

fn element_qname<'a>(node: Node<'a, 'a>, doc_text: &'a str) -> Result<&'a str, SamlError> {
    let slice = doc_text
        .get(node.range())
        .ok_or_else(|| SamlError::document("invalid element range"))?;
    let after_lt = slice
        .strip_prefix('<')
        .ok_or_else(|| SamlError::document("element does not start with '<'"))?;
    let end = after_lt
        .find(|c: char| c.is_ascii_whitespace() || c == '>' || c == '/')
        .ok_or_else(|| SamlError::document("unterminated start tag"))?;
    let qname = &after_lt[..end];
    if qname.is_empty() {
        return Err(SamlError::document("empty element name"));
    }
    Ok(qname)
}

fn write_escaped_attr(out: &mut Vec<u8>, value: &str) {
    for b in value.bytes() {
        match b {
            b'&' => out.extend_from_slice(b"&amp;"),
            b'<' => out.extend_from_slice(b"&lt;"),
            b'"' => out.extend_from_slice(b"&quot;"),
            b'\t' => out.extend_from_slice(b"&#x9;"),
            b'\n' => out.extend_from_slice(b"&#xA;"),
            b'\r' => out.extend_from_slice(b"&#xD;"),
            _ => out.push(b),
        }
    }
}

fn write_escaped_text(out: &mut Vec<u8>, text: &str) {
    for b in text.bytes() {
        match b {
            b'&' => out.extend_from_slice(b"&amp;"),
            b'<' => out.extend_from_slice(b"&lt;"),
            b'>' => out.extend_from_slice(b"&gt;"),
            b'\r' => out.extend_from_slice(b"&#xD;"),
            _ => out.push(b),
        }
    }
}
