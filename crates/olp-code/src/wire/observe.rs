use std::collections::BTreeMap;

use chrono::Utc;
use olp_domain::code::Usage;
use olp_domain::oif::{self, Kind, Limits, Value};
use serde_json::{Map, Value as JsonValue};

use crate::contract::{Observation, Outcome};
use crate::wire::{MAX_BODY, Observer, count_int};

const MAX_REJECTION_BODY: usize = 64 << 10;

pub fn rejection_body(body: &[u8]) -> Vec<u8> {
    if body.is_empty() || body.len() > MAX_REJECTION_BODY {
        return Vec::new();
    }
    body.to_vec()
}

pub fn allowance_charge(usage: &Value) -> Option<Vec<u8>> {
    let vendor = usage.lookup("opencode")?;
    if vendor.kind() != Kind::Object {
        return None;
    }
    let mut obj = Map::new();
    if let Some(src) = vendor
        .lookup("billing_source")
        .and_then(|v| v.text())
        .filter(|s| matches!(s.as_str(), "free" | "balance" | "go" | "go-plus" | "byok"))
    {
        obj.insert("billing_source".to_owned(), JsonValue::String(src));
    }
    if let Some(v) = vendor.lookup("list_cost").as_ref().and_then(charge_amount) {
        obj.insert("list_cost".to_owned(), v);
    }
    if let Some(v) = vendor.lookup("allowance").as_ref().and_then(charge_amount) {
        obj.insert("allowance".to_owned(), v);
    }
    if let Some(v) = usage.lookup("cost").as_ref().and_then(charge_amount) {
        obj.insert("cost".to_owned(), v);
    }
    if let Some(tokens) = vendor.lookup("tokens").as_ref().and_then(reported_tokens) {
        obj.insert("tokens".to_owned(), tokens);
    }
    if obj.is_empty() {
        return None;
    }
    serde_json::to_vec(&JsonValue::Object(obj)).ok()
}

fn reported_tokens(tokens: &Value) -> Option<JsonValue> {
    let mut obj = Map::new();
    for field in [
        "input",
        "output",
        "reasoning",
        "cache_read",
        "cache_write_5m",
        "cache_write_1h",
    ] {
        if let Some(n) = tokens.lookup(field).as_ref().and_then(count_int) {
            obj.insert(field.to_owned(), JsonValue::from(n));
        }
    }
    (!obj.is_empty()).then_some(JsonValue::Object(obj))
}

fn charge_amount(value: &Value) -> Option<JsonValue> {
    if value.kind() != Kind::Number {
        return None;
    }
    let amount: f64 = value.raw().parse().ok()?;
    if !amount.is_finite() || amount.is_sign_negative() {
        return None;
    }
    serde_json::from_str::<JsonValue>(value.raw()).ok()
}

pub struct ChatObserver {
    usage: Usage,
    charge: Option<Vec<u8>>,
    finished: BTreeMap<i64, String>,
    expected: i64,
    invalid: bool,
    terminal: bool,
}

impl ChatObserver {
    pub fn new(choices: i64) -> Self {
        Self {
            usage: Usage::default(),
            charge: None,
            finished: BTreeMap::new(),
            expected: choices.max(1),
            invalid: false,
            terminal: false,
        }
    }

    fn read_root(&mut self, root: &Value) {
        if let Some(choices_val) = root.lookup("choices") {
            let choices = choices_val.elements();
            for choice in &choices {
                let idx = match choice.lookup("index") {
                    None if self.expected == 1 && choices.len() == 1 => Some(0),
                    Some(v) => count_int(&v).filter(|&n| n < self.expected),
                    None => None,
                };
                let Some(index) = idx else {
                    self.invalid = true;
                    continue;
                };
                let reason = choice
                    .lookup("finish_reason")
                    .and_then(|v| v.text())
                    .unwrap_or_default();
                let seen = self.finished.contains_key(&index);
                if let Some(prev) = self.finished.get(&index)
                    && !prev.is_empty()
                    && !reason.is_empty()
                    && prev != &reason
                {
                    self.invalid = true;
                }
                if !seen || !reason.is_empty() {
                    self.finished.insert(index, reason);
                }
            }
        }
        if let Some(usage) = root.lookup("usage")
            && usage.kind() == Kind::Object
        {
            if let Some(charge) = allowance_charge(&usage) {
                self.charge = Some(charge);
            }
            let total_node = usage.lookup("total_tokens");
            let has_total = total_node.is_some();
            let mut u = Usage {
                total: total_node.as_ref().and_then(count_int),
                input: usage.lookup("prompt_tokens").as_ref().and_then(count_int),
                output: usage
                    .lookup("completion_tokens")
                    .as_ref()
                    .and_then(count_int),
                cached: usage
                    .lookup("prompt_tokens_details")
                    .and_then(|d| d.lookup("cached_tokens"))
                    .as_ref()
                    .and_then(count_int),
                reasoning: usage
                    .lookup("completion_tokens_details")
                    .and_then(|d| d.lookup("reasoning_tokens"))
                    .as_ref()
                    .and_then(count_int),
            };
            if !has_total && let (Some(inp), Some(out)) = (u.input, u.output) {
                u.total = Some(inp + out);
            }
            if u.validate().is_err() {
                u = Usage::default();
            }
            self.usage = u;
        }
    }

    fn finish_inner(&mut self) -> Observation {
        self.terminal = true;
        let expected_usize = usize::try_from(self.expected).unwrap_or(usize::MAX);
        let mut kind = if self.invalid || self.finished.len() != expected_usize {
            "incomplete"
        } else {
            "completed"
        };
        for reason in self.finished.values() {
            if reason.is_empty() || reason == "length" {
                kind = "incomplete";
                break;
            }
        }
        Observation {
            terminal: true,
            successful: kind == "completed",
            usage: self.usage,
            allowance_charge: self.charge.clone(),
            outcome: Some(Outcome {
                origin: "upstream".to_owned(),
                kind: kind.to_owned(),
                upstream_status: None,
                observed_at: Utc::now(),
            }),
            ..Observation::default()
        }
    }
}

impl Observer for ChatObserver {
    fn event(&mut self, data: &[u8]) -> Observation {
        if self.terminal {
            return Observation::default();
        }
        if data.trim_ascii() == b"[DONE]" {
            return self.finish_inner();
        }
        let Ok(doc) = parse_object_doc(data) else {
            return Observation::default();
        };
        if doc
            .root()
            .lookup("error")
            .is_some_and(|v| v.kind() == Kind::Object)
        {
            self.terminal = true;
            return failed_observation(0, data);
        }
        self.read_root(&doc.root());
        Observation::default()
    }

    fn unary(&mut self, body: &[u8]) -> Observation {
        if self.terminal {
            return Observation::default();
        }
        let Ok(doc) = parse_object_doc(body) else {
            return Observation::default();
        };
        if doc
            .root()
            .lookup("error")
            .is_some_and(|v| v.kind() == Kind::Object)
        {
            self.terminal = true;
            return failed_observation(0, body);
        }
        if doc.root().lookup("choices").as_ref().map(Value::kind) != Some(Kind::Array) {
            return Observation::default();
        }
        self.read_root(&doc.root());
        self.finish_inner()
    }

    fn finish(&mut self) -> Option<Observation> {
        if self.terminal {
            return None;
        }
        Some(self.finish_inner())
    }
}

#[derive(Default)]
pub struct MessagesObserver {
    input: Option<i64>,
    cache_read: Option<i64>,
    cache_write: Option<i64>,
    output: Option<i64>,
    charge: Option<Vec<u8>>,
    stop: String,
    terminal: bool,
    final_output: bool,
    invalid_usage: bool,
}

impl MessagesObserver {
    pub fn new() -> Self {
        Self::default()
    }

    fn record(&mut self, usage: &Value, is_final: bool) {
        if let Some(charge) = allowance_charge(usage) {
            self.charge = Some(charge);
        }
        for name in [
            "input_tokens",
            "cache_read_input_tokens",
            "cache_creation_input_tokens",
            "output_tokens",
        ] {
            let Some(val) = usage.lookup(name) else {
                continue;
            };
            if val.kind() == Kind::Null && name != "output_tokens" {
                continue;
            }
            let Some(n) = count_int(&val) else {
                self.invalid_usage = true;
                continue;
            };
            match name {
                "input_tokens" => self.input = Some(n),
                "cache_read_input_tokens" => self.cache_read = Some(n),
                "cache_creation_input_tokens" => self.cache_write = Some(n),
                "output_tokens" => {
                    self.output = Some(n);
                    if is_final {
                        self.final_output = true;
                    }
                }
                _ => {}
            }
        }
    }

    fn finish_inner(&mut self) -> Observation {
        self.terminal = true;
        let kind = if self.stop == "max_tokens" {
            "incomplete"
        } else {
            "completed"
        };
        let mut usage = Usage::default();
        if !self.invalid_usage
            && self.final_output
            && let (Some(raw_input), Some(output)) = (self.input, self.output)
        {
            let input = raw_input + self.cache_read.unwrap_or(0) + self.cache_write.unwrap_or(0);
            let candidate = Usage {
                total: Some(input + output),
                input: Some(input),
                output: Some(output),
                cached: self.cache_read,
                reasoning: None,
            };
            if candidate.validate().is_ok() {
                usage = candidate;
            }
        }
        Observation {
            terminal: true,
            successful: kind == "completed",
            usage,
            allowance_charge: self.charge.clone(),
            outcome: Some(Outcome {
                origin: "upstream".to_owned(),
                kind: kind.to_owned(),
                upstream_status: None,
                observed_at: Utc::now(),
            }),
            ..Observation::default()
        }
    }
}

impl Observer for MessagesObserver {
    fn event(&mut self, data: &[u8]) -> Observation {
        if self.terminal {
            return Observation::default();
        }
        let Ok(doc) = parse_object_doc(data) else {
            return Observation::default();
        };
        let root = doc.root();
        match root.lookup("type").and_then(|v| v.text()).as_deref() {
            Some("message_start") => {
                if let Some(usage) = root.lookup("message").and_then(|m| m.lookup("usage")) {
                    self.record(&usage, false);
                }
            }
            Some("message_delta") => {
                if let Some(usage) = root.lookup("usage") {
                    self.record(&usage, true);
                }
                if let Some(stop) = root
                    .lookup("delta")
                    .and_then(|d| d.lookup("stop_reason"))
                    .and_then(|v| v.text())
                    && !stop.is_empty()
                {
                    self.stop = stop;
                }
            }
            Some("message_stop") => return self.finish_inner(),
            Some("error") => {
                self.terminal = true;
                return failed_observation(anthropic_status(&root), data);
            }
            _ => {}
        }
        Observation::default()
    }

    fn unary(&mut self, body: &[u8]) -> Observation {
        if self.terminal {
            return Observation::default();
        }
        let Ok(doc) = parse_object_doc(body) else {
            return Observation::default();
        };
        let root = doc.root();
        match root.lookup("type").and_then(|v| v.text()).as_deref() {
            Some("message") => {
                if let Some(usage) = root.lookup("usage") {
                    self.record(&usage, true);
                }
                self.stop = root
                    .lookup("stop_reason")
                    .and_then(|v| v.text())
                    .unwrap_or_default();
                self.finish_inner()
            }
            None | Some("") => {
                if root
                    .lookup("error")
                    .is_some_and(|v| v.kind() == Kind::Object)
                {
                    self.terminal = true;
                    return failed_observation(0, body);
                }
                Observation::default()
            }
            Some("error") => {
                self.terminal = true;
                failed_observation(0, body)
            }
            _ => Observation::default(),
        }
    }

    fn finish(&mut self) -> Option<Observation> {
        if self.terminal || self.stop.is_empty() {
            return None;
        }
        Some(self.finish_inner())
    }
}

fn anthropic_status(root: &Value) -> u16 {
    let kind = root
        .lookup("error")
        .and_then(|e| e.lookup("type"))
        .and_then(|v| v.text())
        .unwrap_or_default();
    match kind.as_str() {
        "invalid_request_error" => 400,
        "authentication_error" => 401,
        "billing_error" => 402,
        "permission_error" => 403,
        "not_found_error" => 404,
        "request_too_large" => 413,
        "rate_limit_error" => 429,
        "api_error" => 500,
        "overloaded_error" => 529,
        _ => 0,
    }
}

fn failed_observation(status: u16, body: &[u8]) -> Observation {
    Observation {
        terminal: true,
        status,
        outcome: Some(Outcome {
            origin: "upstream".to_owned(),
            kind: "failed".to_owned(),
            upstream_status: (status != 0).then_some(i32::from(status)),
            observed_at: Utc::now(),
        }),
        rejection_body: rejection_body(body),
        ..Observation::default()
    }
}

fn parse_object_doc(data: &[u8]) -> Result<oif::Document, ()> {
    let doc = oif::parse_json(
        data,
        Limits {
            max_bytes: MAX_BODY,
            ..Limits::default()
        },
    )
    .map_err(|_| ())?;
    if doc.root().kind() != Kind::Object {
        return Err(());
    }
    Ok(doc)
}
