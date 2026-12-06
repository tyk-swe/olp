use opentelemetry::KeyValue;

pub const ATTR_STATUS: &str = "olp.status";
pub const ATTR_FIRST_BYTE_MS: &str = "olp.time_to_first_byte_ms";
pub const ATTR_TOTAL_MS: &str = "olp.total_duration_ms";
pub const ATTR_ERROR_CLASS: &str = "olp.error_class";
pub const ERROR_CLASS_CLIENT_CANCELLED: &str = "client_cancelled";

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum StageName {
    AdmissionQueue,
    CacheLookup,
    Guardrail,
    ExecuteTool,
}

impl StageName {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::AdmissionQueue => "admission.queue",
            Self::CacheLookup => "cache.lookup",
            Self::Guardrail => "guardrail",
            Self::ExecuteTool => "execute_tool",
        }
    }
}

pub const fn status_class(code: u16) -> &'static str {
    match code {
        100..=199 => "1xx",
        200..=299 => "2xx",
        300..=399 => "3xx",
        400..=499 => "4xx",
        500..=599 => "5xx",
        _ => "invalid",
    }
}

pub fn error_class_attributes(error_class: &str) -> Vec<KeyValue> {
    if error_class.is_empty() {
        return Vec::new();
    }
    if error_class == ERROR_CLASS_CLIENT_CANCELLED {
        return vec![
            KeyValue::new(ATTR_ERROR_CLASS, error_class.to_owned()),
            KeyValue::new("olp.cancelled", true),
        ];
    }
    vec![KeyValue::new(ATTR_ERROR_CLASS, error_class.to_owned())]
}

pub fn gen_ai_operation(operation: &str, surface: &str, family: &str) -> Option<KeyValue> {
    if operation.is_empty() {
        return None;
    }
    let name = if operation != "generation" {
        operation
    } else if surface == "gemini" {
        "generate_content"
    } else if family == "mistral_fim" {
        "text_completion"
    } else {
        "chat"
    };
    Some(KeyValue::new("gen_ai.operation.name", name.to_owned()))
}

pub fn gen_ai_provider(kind: &str) -> KeyValue {
    let mapped = match kind {
        "anthropic" => "anthropic",
        "azure_openai" => "azure.ai.openai",
        "bedrock" => "aws.bedrock",
        "gemini" => "gcp.gemini",
        "openai" => "openai",
        "vertex_ai" => "gcp.vertex_ai",
        "watsonx" => "ibm.watsonx.ai",
        other => other,
    };
    KeyValue::new("gen_ai.provider.name", mapped.to_owned())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn maps_status_classes_operations_and_providers() {
        assert_eq!(status_class(200), "2xx");
        assert_eq!(status_class(429), "4xx");
        assert_eq!(status_class(503), "5xx");
        assert_eq!(status_class(99), "invalid");
        assert_eq!(status_class(600), "invalid");

        assert_eq!(
            gen_ai_operation("generation", "gemini", ""),
            Some(KeyValue::new("gen_ai.operation.name", "generate_content"))
        );
        assert_eq!(
            gen_ai_operation("generation", "openai", "mistral_fim"),
            Some(KeyValue::new("gen_ai.operation.name", "text_completion"))
        );
        assert_eq!(
            gen_ai_operation("generation", "openai", ""),
            Some(KeyValue::new("gen_ai.operation.name", "chat"))
        );
        assert_eq!(
            gen_ai_provider("bedrock"),
            KeyValue::new("gen_ai.provider.name", "aws.bedrock")
        );
        assert_eq!(
            error_class_attributes(ERROR_CLASS_CLIENT_CANCELLED).len(),
            2
        );
    }
}
