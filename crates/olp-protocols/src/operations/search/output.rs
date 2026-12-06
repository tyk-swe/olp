use olp_domain::oif::{Kind, OifResult, Value, pointer};

use crate::operations::value::{inert, member, string_val};
use crate::operations::{OperationError, Text};

use super::{BRAVE, EXA, PARALLEL, TAVILY, conflict};

pub(crate) fn output_text(result: &OifResult, id: &str) -> Result<Vec<Text>, OperationError> {
    if id == BRAVE {
        return brave_output_text(result);
    }
    let root = result.source().root();
    for f in root.members() {
        let is_known = matches!(f.name.as_str(), "id" | "results" | "server_time")
            || match id {
                TAVILY => matches!(f.name.as_str(), "query" | "response_time" | "request_id"),
                EXA => matches!(f.name.as_str(), "requestId" | "costDollars" | "searchTime"),
                PARALLEL => matches!(
                    f.name.as_str(),
                    "search_id" | "session_id" | "usage" | "warnings"
                ),
                _ => false,
            };
        if !is_known && !inert(&f.value) {
            return Err(conflict(&pointer("", &f.name)));
        }
    }
    let mut out = Vec::new();
    for (i, row) in member(&root, "results").elements().iter().enumerate() {
        let path = format!("/results/{i}");
        for f in row.members() {
            let p = pointer(&path, &f.name);
            match f.name.as_str() {
                "title" | "url" | "snippet" | "content" | "author" | "text" | "summary" => {
                    if f.value.kind() == Kind::String {
                        out.push(Text {
                            pointer: p,
                            value: string_val(&f.value),
                        });
                    } else if !inert(&f.value) {
                        return Err(conflict(&p));
                    }
                }
                "highlights" | "excerpts" => {
                    if f.value.kind() != Kind::Array && !inert(&f.value) {
                        return Err(conflict(&p));
                    }
                    for (j, e) in f.value.elements().iter().enumerate() {
                        if e.kind() == Kind::String {
                            out.push(Text {
                                pointer: format!("{p}/{j}"),
                                value: string_val(e),
                            });
                        } else if !inert(e) {
                            return Err(conflict(&format!("{p}/{j}")));
                        }
                    }
                }
                "id" | "score" | "date" | "last_updated" | "publishedDate" | "publish_date"
                | "favicon" | "image" | "highlightScores" => {}
                _ => {
                    if !inert(&f.value) {
                        return Err(conflict(&p));
                    }
                }
            }
        }
    }
    Ok(out)
}

fn brave_output_text(result: &OifResult) -> Result<Vec<Text>, OperationError> {
    let mut out = Vec::new();
    let root = result.source().root();
    for f in root.members() {
        match f.name.as_str() {
            "type" => {}
            "query" => collect_strings(&f.value, &pointer("", &f.name), &mut out),
            "web" => brave_web_text(&f.value, &mut out)?,
            _ => {
                if !inert(&f.value) {
                    return Err(conflict(&pointer("", &f.name)));
                }
            }
        }
    }
    Ok(out)
}

fn brave_web_text(web: &Value, out: &mut Vec<Text>) -> Result<(), OperationError> {
    for f in web.members() {
        match f.name.as_str() {
            "type" | "family_friendly" => {}
            "results" => {
                for (i, row) in f.value.elements().iter().enumerate() {
                    brave_row_text(row, &format!("/web/results/{i}"), out)?;
                }
            }
            _ => {
                if !inert(&f.value) {
                    return Err(conflict(&pointer("/web", &f.name)));
                }
            }
        }
    }
    Ok(())
}

fn brave_row_text(row: &Value, path: &str, out: &mut Vec<Text>) -> Result<(), OperationError> {
    for f in row.members() {
        let p = pointer(path, &f.name);
        match f.name.as_str() {
            "title" | "url" | "description" => {
                if f.value.kind() == Kind::String {
                    out.push(Text {
                        pointer: p,
                        value: string_val(&f.value),
                    });
                } else if !inert(&f.value) {
                    return Err(conflict(&p));
                }
            }
            "extra_snippets" => {
                if f.value.kind() != Kind::Array && !inert(&f.value) {
                    return Err(conflict(&p));
                }
                for (j, e) in f.value.elements().iter().enumerate() {
                    if e.kind() == Kind::String {
                        out.push(Text {
                            pointer: format!("{p}/{j}"),
                            value: string_val(e),
                        });
                    } else if !inert(e) {
                        return Err(conflict(&format!("{p}/{j}")));
                    }
                }
            }
            "profile" | "meta_url" | "thumbnail" => collect_strings(&f.value, &p, out),
            "is_source_local"
            | "is_source_both"
            | "page_age"
            | "page_fetched"
            | "fetched_content_timestamp"
            | "language"
            | "family_friendly"
            | "type"
            | "subtype"
            | "is_live"
            | "age" => {}
            _ => {
                if !inert(&f.value) {
                    return Err(conflict(&p));
                }
            }
        }
    }
    Ok(())
}

fn collect_strings(v: &Value, ptr: &str, out: &mut Vec<Text>) {
    match v.kind() {
        Kind::String => out.push(Text {
            pointer: ptr.to_owned(),
            value: string_val(v),
        }),
        Kind::Array => {
            for (i, e) in v.elements().iter().enumerate() {
                collect_strings(e, &format!("{ptr}/{i}"), out);
            }
        }
        Kind::Object => {
            for m in v.members() {
                collect_strings(&m.value, &pointer(ptr, &m.name), out);
            }
        }
        _ => {}
    }
}
