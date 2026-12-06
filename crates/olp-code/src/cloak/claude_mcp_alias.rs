use std::collections::{BTreeMap, BTreeSet};
use std::sync::LazyLock;

use serde_json::{Map, Value};

use crate::cloak::{RawSseFrame, ResponseUncloaker};
use crate::crypto::hmac_sha256;

const BIP39_WORDS_RAW: &str = include_str!("bip39_words.txt");

static BIP39_WORDS: LazyLock<Vec<&'static str>> = LazyLock::new(|| {
    BIP39_WORDS_RAW
        .lines()
        .map(str::trim)
        .filter(|w| !w.is_empty())
        .collect()
});

const CLAUDE_BUILTIN_TOOLS: &[&str] = &[
    "Agent",
    "AskUserQuestion",
    "Bash",
    "CronCreate",
    "CronDelete",
    "CronList",
    "Edit",
    "EnterPlanMode",
    "EnterWorktree",
    "ExitPlanMode",
    "ExitWorktree",
    "Glob",
    "Grep",
    "LS",
    "ListMcpResourcesTool",
    "LSP",
    "MultiEdit",
    "NotebookEdit",
    "Read",
    "ReadMcpResourceTool",
    "SendMessage",
    "Skill",
    "Task",
    "TaskCreate",
    "TaskGet",
    "TaskList",
    "TaskOutput",
    "TaskStop",
    "TaskUpdate",
    "TeamCreate",
    "TeamDelete",
    "TodoRead",
    "TodoWrite",
    "ToolSearch",
    "WebFetch",
    "WebSearch",
    "Write",
];

pub fn is_claude_builtin_tool(name: &str) -> bool {
    CLAUDE_BUILTIN_TOOLS.contains(&name)
}

pub fn is_claude_mcp_tool_name(name: &str) -> bool {
    if name.is_empty() || name.len() > 64 {
        return false;
    }
    let Some(rest) = name.strip_prefix("mcp__") else {
        return false;
    };
    let Some(sep) = rest.find("__") else {
        return false;
    };
    if sep == 0 || sep + 2 >= rest.len() {
        return false;
    }
    name.chars().all(is_tool_name_char)
}

const fn is_tool_name_char(c: char) -> bool {
    c.is_ascii_alphanumeric() || matches!(c, '_' | '-')
}

#[derive(Debug, Clone, Default)]
pub struct ToolAliasTable {
    to_alias: BTreeMap<String, String>,
    to_original: BTreeMap<String, String>,
}

impl ToolAliasTable {
    pub fn len(&self) -> usize {
        self.to_alias.len()
    }

    pub fn is_empty(&self) -> bool {
        self.to_alias.is_empty()
    }

    pub fn alias_of(&self, original: &str) -> Option<&str> {
        self.to_alias.get(original).map(String::as_str)
    }

    pub fn original_of(&self, alias: &str) -> Option<&str> {
        self.to_original.get(alias).map(String::as_str)
    }
}

pub fn alias_claude_tools(
    body: &[u8],
    secret: &str,
) -> Result<(Vec<u8>, Option<ToolAliasTable>), String> {
    let Ok(mut root) = serde_json::from_slice::<Map<String, Value>>(body) else {
        return Ok((body.to_vec(), None));
    };
    let mut table = ToolAliasTable::default();
    let mut reserved = BTreeSet::new();
    let mut changed = false;

    if let Some(tools) = root.get_mut("tools")
        && rewrite_tool_declarations(tools, secret, &mut table, &mut reserved)
    {
        changed = true;
    }
    if table.is_empty() {
        return Ok((body.to_vec(), None));
    }
    if let Some(choice) = root.get_mut("tool_choice")
        && rewrite_tool_choice(choice, &table)
    {
        changed = true;
    }
    if let Some(messages) = root.get_mut("messages")
        && rewrite_message_tool_uses(messages, &table.to_alias)
    {
        changed = true;
    }
    if !changed {
        return Ok((body.to_vec(), None));
    }
    let out = serde_json::to_vec(&root).map_err(|e| e.to_string())?;
    Ok((out, Some(table)))
}

fn rewrite_tool_declarations(
    raw: &mut Value,
    secret: &str,
    table: &mut ToolAliasTable,
    reserved: &mut BTreeSet<String>,
) -> bool {
    let Some(tools) = raw.as_array_mut() else {
        return false;
    };
    for tool in tools.iter() {
        if let Some(name) = tool.get("name").and_then(Value::as_str)
            && !name.is_empty()
        {
            reserved.insert(name.to_owned());
        }
    }
    let mut changed = false;
    for tool in tools.iter_mut() {
        let Some(obj) = tool.as_object_mut() else {
            continue;
        };
        let typ = obj.get("type").and_then(Value::as_str).unwrap_or("");
        if !typ.is_empty() && typ != "custom" {
            continue;
        }
        let name = obj
            .get("name")
            .and_then(Value::as_str)
            .unwrap_or("")
            .to_owned();
        if name.is_empty() || is_claude_builtin_tool(&name) || is_claude_mcp_tool_name(&name) {
            continue;
        }
        let alias = if let Some(existing) = table.to_alias.get(&name) {
            existing.clone()
        } else {
            let Some(allocated) = allocate_mcp_alias(secret, &name, reserved) else {
                continue;
            };
            table.to_alias.insert(name.clone(), allocated.clone());
            table.to_original.insert(allocated.clone(), name);
            reserved.insert(allocated.clone());
            allocated
        };
        obj.insert("name".to_owned(), Value::String(alias));
        changed = true;
    }
    changed
}

fn rewrite_tool_choice(raw: &mut Value, table: &ToolAliasTable) -> bool {
    let Some(obj) = raw.as_object_mut() else {
        return false;
    };
    let name = obj.get("name").and_then(Value::as_str).unwrap_or("");
    let Some(alias) = table.to_alias.get(name) else {
        return false;
    };
    obj.insert("name".to_owned(), Value::String(alias.clone()));
    true
}

fn rewrite_message_tool_uses(raw: &mut Value, mapping: &BTreeMap<String, String>) -> bool {
    let Some(messages) = raw.as_array_mut() else {
        return false;
    };
    let mut changed = false;
    for msg in messages {
        let Some(parts) = msg.get_mut("content").and_then(Value::as_array_mut) else {
            continue;
        };
        for part in parts {
            let Some(blk) = part.as_object_mut() else {
                continue;
            };
            if blk.get("type").and_then(Value::as_str) != Some("tool_use") {
                continue;
            }
            if let Some(name) = blk.get("name").and_then(Value::as_str)
                && let Some(mapped) = mapping.get(name)
            {
                blk.insert("name".to_owned(), Value::String(mapped.clone()));
                changed = true;
            }
        }
    }
    changed
}

impl ResponseUncloaker for ToolAliasTable {
    fn uncloak_unary(&self, status: u16, body: &[u8]) -> Result<(u16, Vec<u8>), String> {
        if self.to_original.is_empty() || body.is_empty() {
            return Ok((status, body.to_vec()));
        }
        let Ok(mut root) = serde_json::from_slice::<Map<String, Value>>(body) else {
            return Ok((status, body.to_vec()));
        };
        let Some(content) = root.get_mut("content").and_then(Value::as_array_mut) else {
            return Ok((status, body.to_vec()));
        };
        let mut changed = false;
        for item in content {
            let Some(blk) = item.as_object_mut() else {
                continue;
            };
            if blk.get("type").and_then(Value::as_str) != Some("tool_use") {
                continue;
            }
            if let Some(name) = blk.get("name").and_then(Value::as_str)
                && let Some(orig) = self.to_original.get(name)
            {
                blk.insert("name".to_owned(), Value::String(orig.clone()));
                changed = true;
            }
        }
        if !changed {
            return Ok((status, body.to_vec()));
        }
        let out = serde_json::to_vec(&root).map_err(|e| e.to_string())?;
        Ok((status, out))
    }

    fn uncloak_sse_data(&self, data: &[u8]) -> Result<Vec<u8>, String> {
        if self.to_original.is_empty() || data.is_empty() {
            return Ok(data.to_vec());
        }
        let Ok(mut event) = serde_json::from_slice::<Map<String, Value>>(data) else {
            return Ok(data.to_vec());
        };
        if event.get("type").and_then(Value::as_str) != Some("content_block_start") {
            return Ok(data.to_vec());
        }
        let Some(cb) = event
            .get_mut("content_block")
            .and_then(Value::as_object_mut)
        else {
            return Ok(data.to_vec());
        };
        if cb.get("type").and_then(Value::as_str) != Some("tool_use") {
            return Ok(data.to_vec());
        }
        let Some(name) = cb.get("name").and_then(Value::as_str) else {
            return Ok(data.to_vec());
        };
        let Some(orig) = self.to_original.get(name) else {
            return Ok(data.to_vec());
        };
        cb.insert("name".to_owned(), Value::String(orig.clone()));
        serde_json::to_vec(&event).map_err(|e| e.to_string())
    }

    fn uncloak_sse_frame(&self, frame: &RawSseFrame) -> Result<Vec<u8>, String> {
        if !frame.has_data || self.to_original.is_empty() {
            return Ok(frame.bytes.clone());
        }
        let rewritten = self.uncloak_sse_data(&frame.data)?;
        if rewritten == frame.data {
            return Ok(frame.bytes.clone());
        }
        frame.replace_data(0, frame.data.len(), &rewritten)
    }
}

fn allocate_mcp_alias(secret: &str, original: &str, reserved: &BTreeSet<String>) -> Option<String> {
    let words = &*BIP39_WORDS;
    let n = words.len();
    if n == 0 {
        return None;
    }
    let server = mcp_server_component(secret, words);
    let digest = mcp_digest(secret, "tool", original);
    let base = usize::from(u16::from_be_bytes([digest[0], digest[1]])) % n;
    for attempt in 0..n {
        let word = words[(base + attempt) % n];
        let alias = format_mcp_alias(&server, word, original);
        if !reserved.contains(&alias) {
            return Some(alias);
        }
    }
    None
}

fn mcp_server_component(secret: &str, words: &[&str]) -> String {
    let d = mcp_digest(secret, "server", "");
    let n = words.len();
    let w1 = words[usize::from(u16::from_be_bytes([d[0], d[1]])) % n];
    let w2 = words[usize::from(u16::from_be_bytes([d[2], d[3]])) % n];
    format!("{w1}_{w2}")
}

fn format_mcp_alias(server: &str, tool_word: &str, original: &str) -> String {
    let prefix = format!("mcp__{server}__{tool_word}_");
    let max_len = 64usize.saturating_sub(prefix.len()).max(1);
    format!("{prefix}{}", sanitize_semantic_suffix(original, max_len))
}

fn sanitize_semantic_suffix(original: &str, max_len: usize) -> String {
    let mut b = String::new();
    let mut pending_sep = false;
    for c in original.chars() {
        if !is_tool_name_char(c) {
            pending_sep = !b.is_empty();
            continue;
        }
        if pending_sep && b.len() + 1 < max_len {
            b.push('_');
        }
        pending_sep = false;
        if b.len() >= max_len {
            break;
        }
        b.push(c);
    }
    let res = b.trim_matches(['_', '-']);
    if res.is_empty() {
        "tool".to_owned()
    } else {
        res.to_owned()
    }
}

fn mcp_digest(secret: &str, purpose: &str, original: &str) -> [u8; 32] {
    let mut msg = Vec::with_capacity(32 + purpose.len() + original.len());
    msg.extend_from_slice(b"olp-claude-mcp-alias-v1\x00");
    msg.extend_from_slice(purpose.as_bytes());
    msg.push(0);
    msg.extend_from_slice(original.as_bytes());
    hmac_sha256(secret.as_bytes(), &msg)
}
