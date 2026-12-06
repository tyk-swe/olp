mod chat;
mod completions;
mod responses;
mod usage;

pub use chat::OpenAiChatCodec;
pub use completions::OpenAiCompletionsCodec;
pub use responses::OpenAiResponsesCodec;
pub use usage::{
    decode_chat_usage, decode_responses_usage, parse_error_body, render_chat_usage,
    render_responses_usage,
};

use serde_json::{Map, Value as JsonValue};

use super::CanonicalRequest;

pub(crate) fn copy_param(
    src: &Map<String, JsonValue>,
    dst: &mut CanonicalRequest,
    from: &str,
    to: &str,
) {
    if let Some(val) = src.get(from).filter(|v| !v.is_null()) {
        dst.parameters.insert(to.to_owned(), val.clone());
    }
}
