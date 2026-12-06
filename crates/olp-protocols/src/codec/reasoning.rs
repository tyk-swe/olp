use olp_domain::oif::Kind;
use serde_json::{Map, Value as JsonValue, json};

use crate::wire::{RequestError, WireError, WireFormat, WireRequest};

#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct ReasoningControls {
    pub effort: String,
    pub budget: i64,
    pub visible: bool,
}

impl ReasoningControls {
    pub fn is_active(&self) -> bool {
        !self.effort.is_empty() || self.budget > 0 || self.visible
    }

    pub fn is_off(&self) -> bool {
        self.effort == "none"
    }

    pub fn write_to(
        &self,
        out: &mut Map<String, JsonValue>,
        family: WireFormat,
    ) -> Result<(), WireError> {
        if !self.is_active() {
            return Ok(());
        }
        if matches!(family, WireFormat::AnthropicCount | WireFormat::GeminiCount) {
            return Ok(());
        }
        if matches!(family, WireFormat::Bedrock | WireFormat::BedrockCount) {
            if !self.effort.is_empty() {
                return Err(reasoning_level_error("reasoning_effort", &self.effort));
            }
            return Err(RequestError::new(
                "unsupported_parameter",
                "reasoning controls unsupported",
                "reasoning",
            )
            .into());
        }
        if !self.effort.is_empty()
            && self.effort != "none"
            && !supports_reasoning_level(family, &self.effort)
        {
            let path = match family {
                WireFormat::Responses | WireFormat::InputTokens => "reasoning.effort",
                f if f.surface() == "anthropic" => "output_config.effort",
                f if f.surface() == "gemini" => "generationConfig.thinkingConfig.thinkingLevel",
                _ => "reasoning_effort",
            };
            return Err(reasoning_level_error(path, &self.effort));
        }
        match family {
            WireFormat::Chat => {
                if !self.effort.is_empty() {
                    out.insert("reasoning_effort".to_owned(), json!(self.effort));
                }
            }
            WireFormat::Responses => {
                let mut reasoning = Map::new();
                if !self.effort.is_empty() {
                    reasoning.insert("effort".to_owned(), json!(self.effort));
                }
                if self.visible && !self.is_off() {
                    reasoning.insert("summary".to_owned(), json!("auto"));
                }
                if !reasoning.is_empty() {
                    out.insert("reasoning".to_owned(), JsonValue::Object(reasoning));
                }
            }
            WireFormat::InputTokens => {
                if !self.effort.is_empty() {
                    out.insert("reasoning".to_owned(), json!({ "effort": self.effort }));
                }
            }
            WireFormat::Anthropic => self.write_anthropic(out),
            WireFormat::Gemini | WireFormat::GeminiStream => self.write_gemini(out),
            _ => {}
        }
        Ok(())
    }

    fn write_anthropic(&self, out: &mut Map<String, JsonValue>) {
        if self.is_off() {
            out.insert("thinking".to_owned(), json!({ "type": "disabled" }));
            return;
        }
        let mut thinking = Map::new();
        let mut config = Map::new();
        if !self.effort.is_empty() {
            config.insert("effort".to_owned(), json!(self.effort));
            thinking.insert("type".to_owned(), json!("adaptive"));
        } else if self.budget > 0 {
            thinking.insert("type".to_owned(), json!("enabled"));
            thinking.insert("budget_tokens".to_owned(), json!(self.budget));
        }
        if self.visible {
            thinking
                .entry("type".to_owned())
                .or_insert_with(|| json!("adaptive"));
            thinking.insert("display".to_owned(), json!("summarized"));
        }
        if !thinking.is_empty() {
            out.insert("thinking".to_owned(), JsonValue::Object(thinking));
        }
        merge_object(out, "output_config", config);
    }

    fn write_gemini(&self, out: &mut Map<String, JsonValue>) {
        let mut thinking = Map::new();
        if self.is_off() {
            thinking.insert("thinkingBudget".to_owned(), json!(0));
        } else {
            if !self.effort.is_empty() {
                thinking.insert(
                    "thinkingLevel".to_owned(),
                    json!(self.effort.to_ascii_uppercase()),
                );
            } else if self.budget > 0 {
                thinking.insert("thinkingBudget".to_owned(), json!(self.budget));
            }
            if self.visible {
                thinking.insert("includeThoughts".to_owned(), json!(true));
            }
        }
        let mut gen_cfg = Map::new();
        gen_cfg.insert("thinkingConfig".to_owned(), JsonValue::Object(thinking));
        merge_object(out, "generationConfig", gen_cfg);
    }
}

fn merge_object(out: &mut Map<String, JsonValue>, key: &str, additions: Map<String, JsonValue>) {
    if additions.is_empty() {
        return;
    }
    let mut merged = match out.remove(key) {
        Some(JsonValue::Object(existing)) => existing,
        _ => Map::new(),
    };
    for (k, v) in additions {
        merged.insert(k, v);
    }
    out.insert(key.to_owned(), JsonValue::Object(merged));
}

pub fn supports_reasoning_level(family: WireFormat, level: &str) -> bool {
    match family {
        WireFormat::Chat | WireFormat::Responses | WireFormat::InputTokens => matches!(
            level,
            "none" | "minimal" | "low" | "medium" | "high" | "xhigh" | "max"
        ),
        WireFormat::Anthropic | WireFormat::AnthropicCount => {
            matches!(level, "low" | "medium" | "high" | "xhigh" | "max")
        }
        WireFormat::Gemini | WireFormat::GeminiStream | WireFormat::GeminiCount => {
            matches!(level, "minimal" | "low" | "medium" | "high" | "xhigh")
        }
        _ => false,
    }
}

pub fn reasoning_level_error(path: &str, level: &str) -> WireError {
    RequestError::new(
        "invalid_parameter",
        format!(r#"The selected protocol cannot represent reasoning level "{level}""#),
        path,
    )
    .into()
}

pub fn decode_chat_reasoning(value: Option<&JsonValue>) -> Result<ReasoningControls, WireError> {
    let Some(val) = value.filter(|v| !v.is_null()) else {
        return Ok(ReasoningControls::default());
    };
    let level = val.as_str().ok_or_else(|| {
        RequestError::new(
            "invalid_parameter",
            "Reasoning effort must be a string",
            "reasoning_effort",
        )
    })?;
    if !supports_reasoning_level(WireFormat::Chat, level) {
        return Err(reasoning_level_error("reasoning_effort", level));
    }
    Ok(ReasoningControls {
        effort: level.to_owned(),
        budget: 0,
        visible: !level.is_empty() && level != "none",
    })
}

pub fn decode_responses_reasoning(
    value: Option<&JsonValue>,
) -> Result<ReasoningControls, WireError> {
    let Some(val) = value.filter(|v| !v.is_null()) else {
        return Ok(ReasoningControls::default());
    };
    let obj = val.as_object().ok_or_else(|| {
        RequestError::new(
            "invalid_parameter",
            "reasoning must be an object",
            "reasoning",
        )
    })?;
    let mut controls = ReasoningControls::default();
    if let Some(eff) = obj.get("effort").filter(|v| !v.is_null()) {
        let level = eff.as_str().ok_or_else(|| {
            RequestError::new(
                "invalid_parameter",
                "Reasoning effort must be a string",
                "reasoning.effort",
            )
        })?;
        if !supports_reasoning_level(WireFormat::Responses, level) {
            return Err(reasoning_level_error("reasoning.effort", level));
        }
        level.clone_into(&mut controls.effort);
    }
    if let Some(summary) = obj.get("summary").filter(|v| !v.is_null()) {
        let s = summary.as_str().ok_or_else(|| {
            RequestError::new(
                "invalid_parameter",
                "Reasoning summary must be a string",
                "reasoning.summary",
            )
        })?;
        if !matches!(s, "auto" | "concise" | "detailed") {
            return Err(RequestError::new(
                "invalid_parameter",
                format!(r#"The selected protocol cannot represent reasoning summary "{s}""#),
                "reasoning.summary",
            )
            .into());
        }
        controls.visible = !controls.is_off();
    }
    Ok(controls)
}

pub fn decode_anthropic_reasoning(
    output_config: Option<&JsonValue>,
    thinking: Option<&JsonValue>,
) -> Result<ReasoningControls, WireError> {
    let mut controls = ReasoningControls::default();
    if let Some(cfg) = output_config.and_then(JsonValue::as_object)
        && let Some(eff) = cfg.get("effort").filter(|v| !v.is_null())
    {
        let level = eff.as_str().ok_or_else(|| {
            RequestError::new(
                "invalid_parameter",
                "Reasoning effort must be a string",
                "output_config.effort",
            )
        })?;
        if !supports_reasoning_level(WireFormat::Anthropic, level) {
            return Err(reasoning_level_error("output_config.effort", level));
        }
        level.clone_into(&mut controls.effort);
    }
    if let Some(th) = thinking.and_then(JsonValue::as_object) {
        match th.get("type").and_then(JsonValue::as_str).unwrap_or("") {
            "adaptive" => {}
            "disabled" => {
                "none".clone_into(&mut controls.effort);
            }
            "enabled" => {
                let budget = th
                    .get("budget_tokens")
                    .and_then(JsonValue::as_i64)
                    .ok_or_else(|| {
                        RequestError::new(
                            "invalid_parameter",
                            "thinking.budget_tokens must be an integer",
                            "thinking.budget_tokens",
                        )
                    })?;
                if budget < 1024 {
                    return Err(RequestError::new(
                        "invalid_parameter",
                        format!("thinking.budget_tokens {budget} is below the minimum 1024"),
                        "thinking.budget_tokens",
                    )
                    .into());
                }
                controls.budget = budget;
            }
            _ => {
                return Err(RequestError::new(
                    "unsupported_parameter",
                    "unsupported thinking.type",
                    "thinking.type",
                )
                .into());
            }
        }
        if let Some(display) = th.get("display").and_then(JsonValue::as_str) {
            if !matches!(display, "summarized" | "omitted") {
                return Err(RequestError::new(
                    "unsupported_parameter",
                    "unsupported thinking.display",
                    "thinking.display",
                )
                .into());
            }
            controls.visible = display == "summarized";
        }
    }
    Ok(controls)
}

pub fn decode_gemini_reasoning(value: Option<&JsonValue>) -> Result<ReasoningControls, WireError> {
    let Some(val) = value.filter(|v| !v.is_null()) else {
        return Ok(ReasoningControls::default());
    };
    let obj = val.as_object().ok_or_else(|| {
        RequestError::new(
            "invalid_parameter",
            "thinkingConfig must be an object",
            "generationConfig.thinkingConfig",
        )
    })?;
    let mut controls = ReasoningControls::default();
    if let Some(lvl_val) = obj.get("thinkingLevel").filter(|v| !v.is_null()) {
        let spelled = lvl_val.as_str().ok_or_else(|| {
            RequestError::new(
                "invalid_parameter",
                "thinkingLevel must be a string",
                "generationConfig.thinkingConfig.thinkingLevel",
            )
        })?;
        let lower = spelled.to_ascii_lowercase();
        let upper = spelled.to_ascii_uppercase();
        if (spelled != lower && spelled != upper)
            || !supports_reasoning_level(WireFormat::Gemini, &lower)
        {
            return Err(reasoning_level_error(
                "generationConfig.thinkingConfig.thinkingLevel",
                spelled,
            ));
        }
        controls.effort = lower;
    }
    if let Some(b_val) = obj.get("thinkingBudget").filter(|v| !v.is_null()) {
        let budget = b_val.as_i64().ok_or_else(|| {
            RequestError::new(
                "invalid_parameter",
                "thinkingBudget must be an integer",
                "generationConfig.thinkingConfig.thinkingBudget",
            )
        })?;
        if budget < -1 {
            return Err(RequestError::new(
                "invalid_parameter",
                "thinkingBudget must be positive, zero, or -1",
                "generationConfig.thinkingConfig.thinkingBudget",
            )
            .into());
        }
        if budget == 0 && controls.effort.is_empty() {
            "none".clone_into(&mut controls.effort);
        } else if budget > 0 {
            controls.budget = budget;
        }
    }
    if let Some(inc) = obj.get("includeThoughts").filter(|v| !v.is_null()) {
        let visible = inc.as_bool().ok_or_else(|| {
            RequestError::new(
                "invalid_parameter",
                "includeThoughts must be a boolean",
                "generationConfig.thinkingConfig.includeThoughts",
            )
        })?;
        controls.visible = visible && !controls.is_off();
    }
    Ok(controls)
}

pub fn reasoning_visibility(target: WireFormat, caller: Option<&WireRequest>) -> bool {
    if target == WireFormat::Chat {
        return true;
    }
    if !matches!(target, WireFormat::Gemini | WireFormat::GeminiStream) {
        return false;
    }
    let Some(caller) = caller else {
        return false;
    };
    if !matches!(caller.family, WireFormat::Gemini | WireFormat::GeminiStream) {
        return false;
    }
    let Some(thinking) = caller
        .document()
        .lookup("/generationConfig/thinkingConfig")
        .filter(|v| v.kind() == Kind::Object)
    else {
        return false;
    };
    if thinking.lookup("includeThoughts").and_then(|v| v.as_bool()) != Some(true) {
        return false;
    }
    let budget = thinking.lookup("thinkingBudget").and_then(|v| v.as_i64());
    let has_level = thinking
        .lookup("thinkingLevel")
        .is_some_and(|v| !matches!(v.kind(), Kind::Absent | Kind::Null));
    budget != Some(0) || has_level
}
