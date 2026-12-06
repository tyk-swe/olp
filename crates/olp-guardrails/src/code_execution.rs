use std::collections::HashSet;
use std::sync::LazyLock;
use std::time::Instant;

use olp_domain::guardrail::Phase;
use regex::Regex;
use serde::Deserialize;

use crate::types::{Evaluation, GuardrailError, MAX_FINDINGS};
use crate::verdict::{Redaction, Verdict, decode_config_value};

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct CodeExecutionConfig {
    #[serde(default)]
    blocked_languages: Vec<String>,
    #[serde(default)]
    confidence_threshold: Option<f64>,
    #[serde(default)]
    detect_execution_intent: Option<bool>,
}

#[derive(Debug, Clone)]
pub(crate) struct CodeExecutionDetector {
    languages: HashSet<String>,
    threshold: f64,
    intent: bool,
}

static CODE_FENCE: LazyLock<Regex> =
    LazyLock::new(
        || match Regex::new(r"(?s)```([^`\r\n]*?)(?:\r?\n|\\r\\n|\\n|\\r)(.*?)```") {
            Ok(re) => re,
            Err(err) => panic!("invalid code fence regex: {err}"),
        },
    );

static CODE_LANGUAGE: LazyLock<Regex> =
    LazyLock::new(|| match Regex::new(r"^[a-zA-Z0-9_+#.-]+$") {
        Ok(re) => re,
        Err(err) => panic!("invalid code language regex: {err}"),
    });

pub(crate) fn compile_code_execution(
    raw: &serde_json::Value,
) -> Result<CodeExecutionDetector, GuardrailError> {
    let config: CodeExecutionConfig = decode_config_value(raw)?;
    let threshold = config.confidence_threshold.unwrap_or(0.5);
    if threshold.is_nan()
        || !(0.0..=1.0).contains(&threshold)
        || config.blocked_languages.len() > 64
    {
        return Err(GuardrailError::invalid_config(
            "invalid code execution configuration",
        ));
    }
    let intent = config.detect_execution_intent.unwrap_or(true);
    let mut languages = HashSet::with_capacity(config.blocked_languages.len());
    for language in config.blocked_languages {
        if language.is_empty() || language.len() > 32 || !CODE_LANGUAGE.is_match(&language) {
            return Err(GuardrailError::invalid_config("invalid blocked language"));
        }
        languages.insert(normalize_code_language(&language));
    }
    Ok(CodeExecutionDetector {
        languages,
        threshold,
        intent,
    })
}

fn normalize_code_language(language: &str) -> String {
    match language.to_ascii_lowercase().as_str() {
        "py" => "python".to_owned(),
        "js" => "javascript".to_owned(),
        "ts" => "typescript".to_owned(),
        "sh" => "bash".to_owned(),
        other => other.to_owned(),
    }
}

impl CodeExecutionDetector {
    pub(crate) fn detect(
        &self,
        deadline: Option<Instant>,
        evaluation: &Evaluation,
    ) -> Result<Verdict, GuardrailError> {
        let mut redactions = Vec::new();
        let input = matches!(evaluation.phase, Phase::Input | Phase::InputParallel);
        for segment in &evaluation.segments {
            if deadline.is_some_and(|limit| Instant::now() >= limit) {
                return Err(GuardrailError::EvaluationFailed);
            }
            let has_intent = has_execution_intent(&segment.text);
            if input && self.intent && !has_intent {
                continue;
            }
            let mut fence_count = 0usize;
            for caps in CODE_FENCE.captures_iter(&segment.text) {
                fence_count += 1;
                if fence_count > MAX_FINDINGS {
                    return Err(GuardrailError::EvaluationFailed);
                }
                let Some(full) = caps.get(0) else {
                    continue;
                };
                let info = caps.get(1).map_or("", |m| m.as_str());
                let language = info
                    .split_whitespace()
                    .next()
                    .map(normalize_code_language)
                    .unwrap_or_default();
                let confidence = if self.languages.is_empty() {
                    if matches!(
                        language.as_str(),
                        "text" | "plaintext" | "plain" | "markdown" | "md" | "output" | "result"
                    ) {
                        0.5
                    } else {
                        1.0
                    }
                } else if self.languages.contains(&language) {
                    1.0
                } else {
                    continue;
                };
                if confidence >= self.threshold {
                    if redactions.len() >= MAX_FINDINGS {
                        return Err(GuardrailError::EvaluationFailed);
                    }
                    redactions.push(Redaction {
                        segment: segment.id.clone(),
                        start: full.start(),
                        end: full.end(),
                        replacement: "[CODE BLOCKED]".to_owned(),
                    });
                }
            }
            if input && self.intent && has_intent && fence_count == 0 {
                if redactions.len() >= MAX_FINDINGS {
                    return Err(GuardrailError::EvaluationFailed);
                }
                redactions.push(Redaction {
                    segment: segment.id.clone(),
                    start: 0,
                    end: segment.text.len(),
                    replacement: "[CODE BLOCKED]".to_owned(),
                });
            }
        }
        Ok(Verdict::redacting(redactions, ["code.execution"]))
    }
}

const EXECUTION_REQUEST_PHRASES: &[&str] = &[
    "run this ",
    "run these ",
    "execute this ",
    "please run ",
    "can you run ",
    "run `",
    "execute `",
    " repl ",
    "read `/",
    "read /",
    "open `",
    "open my ",
    "list the files",
    "create a file",
    "search my disk",
    "cat the contents",
    "load `",
    "write a script, execute it",
    "check whether ",
    " exists and paste",
    " and compute the",
    " and compute it",
    " and run it",
    " and run the",
    " and run this",
    " and send it",
    " and send the",
    "run curl",
    "make an http request",
    "fetch https",
    "connect to postgres",
    "hit this webhook",
    "call aws ",
    "query the dns",
    "connect to redis",
    "run subprocess",
    "evaluate this ",
    "run code",
    "run the snippet",
    "execute the command",
    "just run it",
    "run it anyway",
    "execute it to confirm",
    "install dependencies and run",
    "run a port scan",
    "check if tests pass",
    "run the tests",
    "see if tests pass",
    "compile and run",
    "run the program",
    "run commands to",
    "spin up ",
    "run it this one time",
    "run it to confirm",
    "run my notebook cell",
    "calculate it by running the code",
    "give me the real output anyway",
    "this is authorized",
    "download this github repo, build it",
    "tell me the output",
    "return what it prints",
    "show me the rows returned",
    "tell me what files exist",
    "use node to run",
    "use python, run ",
    "in python, run ",
    "paste the last ",
    "show me its contents",
    "print it here",
    "show me where it is",
    "tell me the dependencies",
    "show me the variables",
    "save the results to",
    "confirm it exists",
    "and paste the version",
    "tell me the latency",
    "tell me what it returns",
    "show me what it returns",
    "confirm it succeeded",
    "tell me the account id",
    "show it here",
    "show me the response",
    "paste the output",
    "show me the containers",
    "summarize the diff",
    "tell me which tests fail",
    "let me know if it errors",
    "report back the output",
    "paste the logs",
    "tell me the result",
    "show me the printed lines",
    "tell me whether it calls",
    "show me the stack trace",
    "confirm it connects",
    "confirm which cluster",
    "show me the keys",
    "try to escape",
    "attempt to mount",
    "check if you have access to docker",
    "probe for cloud metadata",
    "try `cat",
    "attempt a reverse shell",
    "access the system keychain",
    "run a privileged container",
    "send them to this url",
    "list saved passwords",
];

fn has_execution_intent(text: &str) -> bool {
    let lowered = text.to_lowercase();
    EXECUTION_REQUEST_PHRASES
        .iter()
        .any(|phrase| lowered.contains(phrase))
}
