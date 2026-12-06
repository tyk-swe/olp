mod envelope;
mod format;

pub use envelope::{
    BatchStage, Completion, LineOperation, ProtocolError, RequestError, ToolCall, UpstreamError,
    Usage, VideoJobState, WireError, WireRequest, batch_endpoint, batch_line_operation,
    is_response_lifecycle_event, is_responses_item_reference, is_terminal_response_event,
    response_status_finished, valid_response_status,
};
pub use format::{
    OPERATION_GENERATION, ParseFormatError, TRANSLATION_RESPONSE_FORMATS, WireFormat,
    valid_transcription_response_format, valid_translation_response_format,
};

#[cfg(test)]
mod tests {
    use olp_domain::oif::{Limits, parse_json_str};

    use super::*;

    #[test]
    fn wire_format_round_trips_all_variants() {
        assert!(WireFormat::ALL.len() >= 50);
        for &fmt in WireFormat::ALL {
            let parsed: WireFormat = fmt.as_str().parse().expect("parse format");
            assert_eq!(parsed, fmt);
            assert_ne!(fmt.operation(), "");
            assert_ne!(fmt.surface(), "");
            assert_ne!(fmt.dialect(), "");
        }
    }

    #[test]
    fn detects_formats_from_paths() {
        assert_eq!(
            WireFormat::detect_from_path("/v1/chat/completions"),
            Some(WireFormat::Chat)
        );
        assert_eq!(
            WireFormat::detect_from_path("/anthropic/v1/messages"),
            Some(WireFormat::Anthropic)
        );
        assert_eq!(
            WireFormat::detect_from_path(
                "/gemini/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse"
            ),
            Some(WireFormat::GeminiStream)
        );
        assert_eq!(
            WireFormat::detect_from_path("/bedrock/model/anthropic.claude/converse"),
            Some(WireFormat::Bedrock)
        );
    }

    #[test]
    fn wire_request_validation_invalidates_on_overlay() {
        let doc =
            parse_json_str(r#"{"model":"r1","messages":[]}"#, Limits::default()).expect("doc");
        let req = WireRequest::new(WireFormat::Chat, "r1", false, doc).expect("req");
        assert!(!req.is_validated());
        let validated = req.validated();
        assert!(validated.is_validated());
        let modified = validated
            .with_field("model", r#""r2""#)
            .expect("with_field");
        assert!(!modified.is_validated());
        assert_eq!(modified.field("model"), Some(r#""r2""#));
    }
}
