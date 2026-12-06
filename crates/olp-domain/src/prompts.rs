use std::collections::{BTreeMap, BTreeSet};

use serde::{Deserialize, Serialize};
use thiserror::Error;

pub const MAX_TEMPLATE_BYTES: usize = 64 << 10;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Error)]
pub enum PromptError {
    #[error("invalid prompt template or variables")]
    InvalidTemplate,
    #[error("rendered prompt exceeds input limit")]
    RenderTooLarge,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Message {
    pub role: String,
    pub content: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct VariableProperty {
    #[serde(rename = "type")]
    pub kind: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct VariableSchema {
    #[serde(rename = "type")]
    pub kind: String,
    pub properties: BTreeMap<String, VariableProperty>,
    pub required: Vec<String>,
    #[serde(rename = "additionalProperties")]
    pub additional_properties: bool,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Parameters {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub temperature: Option<f64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub top_p: Option<f64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_output_tokens: Option<i64>,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Definition {
    pub messages: Vec<Message>,
    pub variable_schema: Option<VariableSchema>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub default_parameters: Option<Parameters>,
}

impl Definition {
    pub fn validate(&self) -> Result<(), PromptError> {
        let names = self.variable_names()?;
        self.validate_with_names(&names)
    }

    pub fn render_messages(
        &self,
        vars: &BTreeMap<String, String>,
        limit: usize,
    ) -> Result<Vec<Message>, PromptError> {
        let names = self.variable_names()?;
        self.validate_with_names(&names)?;
        if vars.len() != names.len() {
            return Err(PromptError::InvalidTemplate);
        }
        for name in vars.keys() {
            if !names.iter().any(|n| n == name) {
                return Err(PromptError::InvalidTemplate);
            }
        }
        let mut remaining = limit;
        let mut rendered = Vec::with_capacity(self.messages.len());
        for message in &self.messages {
            let content = render_template(&message.content, vars, remaining)?;
            remaining = remaining.saturating_sub(content.len());
            rendered.push(Message {
                role: message.role.clone(),
                content,
            });
        }
        Ok(rendered)
    }

    fn variable_names(&self) -> Result<Vec<String>, PromptError> {
        let schema = self
            .variable_schema
            .as_ref()
            .ok_or(PromptError::InvalidTemplate)?;
        let encoded = serde_json::to_vec(schema).map_err(|_| PromptError::InvalidTemplate)?;
        if encoded.len() > MAX_TEMPLATE_BYTES
            || schema.kind != "object"
            || schema.additional_properties
            || schema.properties.len() > 256
            || schema.required.len() != schema.properties.len()
        {
            return Err(PromptError::InvalidTemplate);
        }
        let mut seen = BTreeSet::new();
        for name in &schema.required {
            let Some(prop) = schema.properties.get(name) else {
                return Err(PromptError::InvalidTemplate);
            };
            if prop.kind != "string" || !seen.insert(name.as_str()) {
                return Err(PromptError::InvalidTemplate);
            }
        }
        Ok(schema.required.clone())
    }

    fn validate_with_names(&self, names: &[String]) -> Result<(), PromptError> {
        if names.len() > 256 || !valid_parameters(self.default_parameters.as_ref()) {
            return Err(PromptError::InvalidTemplate);
        }
        let mut seen = BTreeSet::new();
        for name in names {
            if !valid_variable_name(name) || !seen.insert(name.as_str()) {
                return Err(PromptError::InvalidTemplate);
            }
        }
        if self.messages.is_empty() || self.messages.len() > 256 {
            return Err(PromptError::InvalidTemplate);
        }
        if !valid_messages(&self.messages, names, MAX_TEMPLATE_BYTES) {
            return Err(PromptError::InvalidTemplate);
        }
        for name in names {
            let needle = format!("{{{{{name}}}}}");
            if !self.messages.iter().any(|m| m.content.contains(&needle)) {
                return Err(PromptError::InvalidTemplate);
            }
        }
        Ok(())
    }
}

fn valid_variable_name(name: &str) -> bool {
    let bytes = name.as_bytes();
    (1..=64).contains(&bytes.len())
        && (bytes[0].is_ascii_alphabetic() || bytes[0] == b'_')
        && bytes[1..]
            .iter()
            .all(|&b| b.is_ascii_alphanumeric() || b == b'_')
}

fn valid_parameters(params: Option<&Parameters>) -> bool {
    let Some(p) = params else {
        return true;
    };
    let temp_ok = p
        .temperature
        .is_none_or(|t| !t.is_nan() && (0.0..=2.0).contains(&t));
    let top_p_ok = p
        .top_p
        .is_none_or(|t| !t.is_nan() && (0.0..=1.0).contains(&t));
    let tokens_ok = p
        .max_output_tokens
        .is_none_or(|n| (1..=i64::from(i32::MAX)).contains(&n));
    temp_ok && top_p_ok && tokens_ok
}

fn valid_messages(messages: &[Message], names: &[String], max_bytes: usize) -> bool {
    let mut remaining = max_bytes;
    for (idx, message) in messages.iter().enumerate() {
        if !matches!(message.role.as_str(), "system" | "user" | "assistant")
            || (message.role == "system" && idx > 0)
            || message.content.len() > remaining
        {
            return false;
        }
        let mut parts = message.content.split("{{");
        if let Some(prefix) = parts.next()
            && prefix.contains("}}")
        {
            return false;
        }
        for part in parts {
            let Some((name, rest)) = part.split_once("}}") else {
                return false;
            };
            if !names.iter().any(|n| n == name) || rest.contains("}}") || !valid_variable_name(name)
            {
                return false;
            }
        }
        remaining -= message.content.len();
    }
    true
}

fn render_template(
    template: &str,
    vars: &BTreeMap<String, String>,
    limit: usize,
) -> Result<String, PromptError> {
    let mut parts = template.split("{{");
    let first = parts.next().unwrap_or_default();
    if first.len() > limit {
        return Err(PromptError::RenderTooLarge);
    }
    let mut out = String::with_capacity(first.len());
    out.push_str(first);
    for part in parts {
        let (name, rest) = part.split_once("}}").ok_or(PromptError::InvalidTemplate)?;
        let value = vars.get(name).map_or("", String::as_str);
        if out.len() + value.len() + rest.len() > limit {
            return Err(PromptError::RenderTooLarge);
        }
        out.push_str(value);
        out.push_str(rest);
    }
    Ok(out)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn sample_definition() -> Definition {
        Definition {
            messages: vec![
                Message {
                    role: "system".to_owned(),
                    content: "You help {{audience}}.".to_owned(),
                },
                Message {
                    role: "user".to_owned(),
                    content: "Answer {{question}}".to_owned(),
                },
            ],
            variable_schema: Some(VariableSchema {
                kind: "object".to_owned(),
                properties: BTreeMap::from([
                    (
                        "audience".to_owned(),
                        VariableProperty {
                            kind: "string".to_owned(),
                        },
                    ),
                    (
                        "question".to_owned(),
                        VariableProperty {
                            kind: "string".to_owned(),
                        },
                    ),
                ]),
                required: vec!["audience".to_owned(), "question".to_owned()],
                additional_properties: false,
            }),
            default_parameters: Some(Parameters {
                temperature: Some(0.5),
                top_p: Some(0.9),
                max_output_tokens: Some(512),
            }),
        }
    }

    #[test]
    fn validates_and_renders_prompt_templates() {
        let def = sample_definition();
        assert!(def.validate().is_ok());

        let vars = BTreeMap::from([
            ("audience".to_owned(), "engineers".to_owned()),
            ("question".to_owned(), "how?".to_owned()),
        ]);
        let rendered = def.render_messages(&vars, 1024).expect("render");
        assert_eq!(rendered[0].content, "You help engineers.");
        assert_eq!(rendered[1].content, "Answer how?");

        assert_eq!(
            def.render_messages(&vars, 10),
            Err(PromptError::RenderTooLarge)
        );
    }

    #[test]
    fn rejects_system_message_after_first_or_unused_variable() {
        let mut def = sample_definition();
        def.messages[1].role = "system".to_owned();
        assert_eq!(def.validate(), Err(PromptError::InvalidTemplate));

        let mut unused = sample_definition();
        unused.messages[1].content = "No placeholder here".to_owned();
        assert_eq!(unused.validate(), Err(PromptError::InvalidTemplate));
    }
}
