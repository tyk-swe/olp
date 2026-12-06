use std::collections::HashMap;
use std::sync::Arc;

use olp_domain::authority::Authority;
use olp_domain::guardrail::{Evidence, Phase};
use olp_domain::oif::{self, Limits};
use olp_guardrails::{
    Engine as GuardrailEngine, EvaluationResult, GuardrailError, JsonSurface, Masking, Segment,
    SegmentKind, tool_json_surface,
};
use olp_routing::View;
use olp_runtime::Release;
use serde_json::value::RawValue;

use crate::auth::BoxFuture;
use crate::mcp::upstream::{MAX_UPSTREAM_BODY_BYTES, ToolContent, ToolResult};

pub trait ToolPolicies: Send + Sync {
    fn tool_guardrail_engine(&self, toolset_id: &str, key_id: &str)
    -> Option<Arc<GuardrailEngine>>;
}

impl ToolPolicies for View {
    fn tool_guardrail_engine(
        &self,
        toolset_id: &str,
        key_id: &str,
    ) -> Option<Arc<GuardrailEngine>> {
        View::tool_guardrail_engine(self, toolset_id, key_id)
    }
}

pub struct GuardrailEvaluation {
    pub authority: Authority,
    pub release: Option<Arc<Release>>,
    pub engine: Arc<GuardrailEngine>,
    pub request_id: String,
    pub phase: Phase,
    pub segments: Vec<Segment>,
    pub masks: Arc<Masking>,
}

pub trait ToolGuardrailEvaluator: Send + Sync {
    fn evaluate(
        &self,
        eval: GuardrailEvaluation,
    ) -> BoxFuture<'_, Result<EvaluationResult, GuardrailError>>;
}

pub struct ToolGuardrailState {
    pub engine: Arc<GuardrailEngine>,
    pub masks: Arc<Masking>,
    pub decisions: Vec<Evidence>,
}

impl ToolGuardrailState {
    pub fn new(engine: Arc<GuardrailEngine>) -> Self {
        Self {
            engine,
            masks: Arc::new(Masking::default()),
            decisions: Vec::new(),
        }
    }
}

pub struct ToolResultSurface {
    pub segments: Vec<Segment>,
    pub structured: Option<Arc<JsonSurface>>,
    pub opaque: bool,
}

pub fn project_tool_result(
    tool_alias: &str,
    result: &ToolResult,
) -> Result<ToolResultSurface, GuardrailError> {
    let mut segments: Vec<Segment> = result
        .content
        .iter()
        .enumerate()
        .filter(|(_, block)| block.kind == "text")
        .map(|(index, block)| {
            let mut seg = Segment::default();
            seg.id = format!("content{index}");
            seg.kind = SegmentKind::ToolResult;
            tool_alias.clone_into(&mut seg.tool_name);
            seg.untrusted = true;
            seg.text.clone_from(&block.text);
            seg
        })
        .collect();
    let opaque = result.content.iter().any(|block| block.kind != "text");
    let Some(raw) = result
        .structured_content
        .as_deref()
        .filter(|r| !r.get().is_empty() && r.get() != "null")
    else {
        return Ok(ToolResultSurface {
            segments,
            structured: None,
            opaque,
        });
    };
    let document = oif::parse_json(
        raw.get().as_bytes(),
        Limits {
            max_bytes: MAX_UPSTREAM_BODY_BYTES,
            ..Limits::default()
        },
    )
    .map_err(|_| GuardrailError::SurfaceUnavailable)?;
    let structured = tool_json_surface(document, tool_alias, true);
    segments.extend(structured.segments());
    Ok(ToolResultSurface {
        segments,
        structured: Some(structured),
        opaque,
    })
}

pub fn apply_tool_result(
    result: &ToolResult,
    surface: &ToolResultSurface,
    segments: &[Segment],
) -> Result<ToolResult, GuardrailError> {
    let texts: HashMap<&str, &str> = segments
        .iter()
        .map(|seg| (seg.id.as_str(), seg.text.as_str()))
        .collect();
    let mut content = Vec::with_capacity(result.content.len());
    for (index, block) in result.content.iter().enumerate() {
        if block.kind != "text" {
            content.push(block.clone());
            continue;
        }
        let id = format!("content{index}");
        let text = texts
            .get(id.as_str())
            .copied()
            .ok_or(GuardrailError::SurfaceUnavailable)?;
        content.push(ToolContent {
            kind: block.kind.clone(),
            text: text.to_owned(),
            data: block.data.clone(),
            mime_type: block.mime_type.clone(),
        });
    }
    let structured_content = match &surface.structured {
        None => result.structured_content.clone(),
        Some(structured) => {
            let doc = structured.apply(segments)?;
            let raw = RawValue::from_string(doc.raw().to_owned())
                .map_err(|_| GuardrailError::SurfaceUnavailable)?;
            Some(raw)
        }
    };
    Ok(ToolResult {
        content,
        structured_content,
        is_error: result.is_error,
    })
}
