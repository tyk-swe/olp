use std::collections::BTreeMap;
use std::sync::{Arc, Mutex};

use olp_domain::oif::Kind;

use crate::wire::{OPERATION_GENERATION, WireFormat, WireRequest};

use super::breakdown::{Breakdown, Category, InputBreakdown, MeteredBreakdown};
use super::estimate::{
    Counter, DEFAULT_OUTPUT_TOKENS, EXACT_BYTES, Family, MAX_TOKENS, Meter, Provenance,
    add_bounded, multiply_bounded, weaker,
};
use super::node::{Node, integer_value, json_object};
use super::walk::{Input, PROMPT_FIELDS, Walker, prompt_members};
use super::walk_dialects::{field_of, output_bounds};

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Count {
    pub tokens: i64,
    pub provenance: Provenance,
}

#[derive(Debug, Clone)]
struct CountedEntry {
    family: Family,
    count: Count,
    context: i64,
    detail: Option<Breakdown>,
}

#[derive(Default)]
struct Tally {
    counted: Vec<CountedEntry>,
}

#[derive(Clone)]
pub struct Prompt {
    request: Option<WireRequest>,
    generation: bool,
    input: Input,
    tally: Arc<Mutex<Tally>>,
    retained_input: i64,
}

impl Prompt {
    pub fn walk(request: Option<WireRequest>) -> Self {
        Self::build(request, None)
    }

    pub fn walk_with_breakdown(request: Option<WireRequest>) -> Self {
        Self::build(request, Some(InputBreakdown::default()))
    }

    fn build(request: Option<WireRequest>, breakdown: Option<InputBreakdown>) -> Self {
        let generation = request
            .as_ref()
            .is_none_or(|r| r.family.operation() == OPERATION_GENERATION);
        let mut input = Input {
            breakdown,
            ..Input::default()
        };
        if let Some(req) = request.as_ref() {
            let root = req.oif().document().root();
            let mut walker = Walker {
                input: &mut input,
                category: Category::Unclassified,
            };
            walker.walk_input(req.family, |name| Node::from_value(root.lookup(name)));
        }
        Self {
            request,
            generation,
            input,
            tally: Arc::new(Mutex::new(Tally::default())),
            retained_input: 0,
        }
    }

    pub fn with_retained_input_tokens(&self, tokens: i64) -> Self {
        let mut copy = self.clone();
        copy.retained_input = tokens.clamp(0, MAX_TOKENS);
        copy
    }

    pub fn request(&self) -> Option<&WireRequest> {
        self.request.as_ref()
    }

    pub fn follow(&mut self, source: &Self) {
        if let (Some(a), Some(b)) = (self.request.as_ref(), source.request.as_ref())
            && (a.family == WireFormat::Completions || b.family == WireFormat::Completions)
            && a.field("prompt") != b.field("prompt")
        {
            return;
        }
        if !Arc::ptr_eq(&self.tally, &source.tally) && self.input.eq_input(&source.input) {
            self.tally = Arc::clone(&source.tally);
        }
    }

    pub fn input(&self, counter: Counter) -> Count {
        self.compute_input(counter).0
    }

    fn retained_count(&self, mut count: Count, context: i64) -> (Count, i64) {
        count.tokens = add_bounded(count.tokens, self.retained_input);
        (count, add_bounded(context, self.retained_input))
    }

    fn compute_input(&self, counter: Counter) -> (Count, i64, Option<Breakdown>) {
        let family = counter.family();
        if let Ok(guard) = self.tally.lock()
            && let Some(entry) = guard.counted.iter().find(|e| e.family == family)
        {
            let (count, context) = self.retained_count(entry.count, entry.context);
            return (count, context, entry.detail);
        }
        let (count, context, detail) = self.evaluate_input(counter);
        if let Ok(mut guard) = self.tally.lock() {
            guard.counted.push(CountedEntry {
                family,
                count,
                context,
                detail,
            });
        }
        let (total, with_retained) = self.retained_count(count, context);
        (total, with_retained, detail)
    }

    fn evaluate_input(&self, counter: Counter) -> (Count, i64, Option<Breakdown>) {
        if let Some(req) = self.request.as_ref()
            && req.family == WireFormat::Completions
            && let Some(prompt_val) = req.oif().document().root().lookup("prompt")
        {
            let items = prompt_val.elements();
            if let Some(first) = items.first()
                && matches!(first.kind(), Kind::String | Kind::Array)
            {
                let mut budget = EXACT_BYTES;
                let mut total_tokens = 0i64;
                let mut provenance: Option<Provenance> = None;
                let mut context = 0i64;
                let mut detail: Option<Breakdown> = None;
                for item in items {
                    let mut single = Input {
                        breakdown: self.input.breakdown.map(|_| InputBreakdown::default()),
                        ..Input::default()
                    };
                    let mut walker = Walker {
                        input: &mut single,
                        category: Category::Conversation,
                    };
                    walker.embedding(&Node::Value(item));
                    let (part, components) =
                        count_with_budget(counter, &single, false, Some(&mut budget));
                    if part.tokens > context || detail.is_none() {
                        detail = components;
                    }
                    context = context.max(part.tokens);
                    total_tokens = add_bounded(total_tokens, part.tokens);
                    provenance = Some(match provenance {
                        None => part.provenance,
                        Some(prev) => weaker(prev, part.provenance),
                    });
                }
                return (
                    Count {
                        tokens: total_tokens,
                        provenance: provenance.unwrap_or(Provenance::Heuristic),
                    },
                    context,
                    detail,
                );
            }
        }
        let (count, detail) = count_with_budget(counter, &self.input, false, None);
        let context = count.tokens;
        (count, context, detail)
    }

    pub fn estimate(&self, counter: Counter, defaults: &BTreeMap<String, String>) -> Estimate {
        let (count, context, detail) = self.compute_input(counter);
        let mut est = Estimate {
            input: count.tokens,
            context_input: context,
            breakdown: None,
            output: None,
            candidates: 1,
            provenance: count.provenance,
            family: counter.family(),
            generation: self.generation,
            input_copies: 1,
        };
        if let Some(extra) = self.defaulted(defaults) {
            let (more, _) = count_with_budget(counter, &extra, self.input.messages > 0, None);
            est.input = add_bounded(est.input, more.tokens);
            est.context_input = add_bounded(est.context_input, more.tokens);
            est.provenance = weaker(est.provenance, more.provenance);
        }
        if self.generation {
            let (out, cands) = output_bounds(self.request.as_ref(), defaults);
            est.output = out;
            est.candidates = cands;
        } else {
            est.input = est.input.max(1);
            est.context_input = est.context_input.max(1);
        }
        if let Some(d) = detail {
            est.breakdown = Some(d.with_remainder(est.context_input));
        }
        if let Some(req) = self.request.as_ref()
            && req.family == WireFormat::Completions
        {
            let mut copies = 1i64;
            for name in ["n", "best_of"] {
                if let Some(n) = integer_value(field_of(Some(req), defaults, name)) {
                    copies = copies.max(n);
                }
            }
            est.input_copies = copies;
        }
        est
    }

    fn defaulted(&self, defaults: &BTreeMap<String, String>) -> Option<Input> {
        let req = self.request.as_ref()?;
        let has_prompt_default = PROMPT_FIELDS
            .iter()
            .any(|name| may_hold_prompt(name, defaults.get(*name).map(String::as_str)));
        if !has_prompt_default {
            return None;
        }
        let mut extra = Input::default();
        let mut walker = Walker {
            input: &mut extra,
            category: Category::Unclassified,
        };
        walker.walk_input(req.family, |name| {
            let fallback = defaults.get(name).map(String::as_str);
            if !may_hold_prompt(name, fallback) {
                return Node::Absent;
            }
            let own = req.field(name);
            if name == "generationConfig" {
                return Node::from_raw(unset_members(own, fallback.unwrap_or_default()));
            }
            if own.is_some_and(|s| !s.is_empty()) {
                return Node::Absent;
            }
            Node::from_raw(fallback.map(str::to_owned))
        });
        if extra.is_empty() { None } else { Some(extra) }
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Estimate {
    pub input: i64,
    pub context_input: i64,
    pub breakdown: Option<Breakdown>,
    pub output: Option<i64>,
    pub candidates: i64,
    pub provenance: Provenance,
    pub family: Family,
    generation: bool,
    input_copies: i64,
}

impl Estimate {
    pub fn tokens(&self) -> i64 {
        if !self.generation {
            return self.input.max(1);
        }
        add_bounded(self.input_exposure(), self.reply()).max(1)
    }

    pub fn input_exposure(&self) -> i64 {
        multiply_bounded(self.input, self.input_copies.max(1))
    }

    pub fn reply(&self) -> i64 {
        if !self.generation {
            return 0;
        }
        let bound = self.output.unwrap_or(DEFAULT_OUTPUT_TOKENS);
        multiply_bounded(bound.max(1), self.candidates.max(1))
    }
}

pub fn estimate_request(
    request: &WireRequest,
    model: &str,
    factors: &BTreeMap<Family, f64>,
    defaults: &BTreeMap<String, String>,
) -> Estimate {
    let counter = Counter::for_model(model, factors);
    Prompt::walk(Some(request.clone())).estimate(counter, defaults)
}

pub fn estimate_request_with_breakdown(
    request: &WireRequest,
    model: &str,
    factors: &BTreeMap<Family, f64>,
    defaults: &BTreeMap<String, String>,
) -> Estimate {
    let counter = Counter::for_model(model, factors);
    Prompt::walk_with_breakdown(Some(request.clone())).estimate(counter, defaults)
}

fn may_hold_prompt(name: &str, raw: Option<&str>) -> bool {
    let Some(raw) = raw else {
        return false;
    };
    if raw.is_empty() {
        return false;
    }
    let Some(members) = prompt_members(name) else {
        return true;
    };
    if raw.contains("\\u") {
        return true;
    }
    members.iter().any(|m| raw.contains(m))
}

fn unset_members(own: Option<&str>, fallback: &str) -> Option<String> {
    let own = match own {
        Some(s) if !s.is_empty() => s,
        _ => return Some(fallback.to_owned()),
    };
    let sent = json_object(own)?;
    let mut unset = json_object(fallback)?;
    unset.retain(|k, _| !sent.contains_key(k));
    if unset.is_empty() {
        return None;
    }
    let mut out = String::from("{");
    for (idx, (k, v)) in unset.iter().enumerate() {
        if idx > 0 {
            out.push(',');
        }
        if let Ok(key_json) = serde_json::to_string(k) {
            out.push_str(&key_json);
            out.push(':');
            out.push_str(v);
        }
    }
    out.push('}');
    Some(out)
}

fn count_with_budget(
    counter: Counter,
    input: &Input,
    primed: bool,
    budget: Option<&mut usize>,
) -> (Count, Option<Breakdown>) {
    let mut m = counter.meter();
    if let Some(ref b) = budget {
        m.budget = m.budget.min(**b);
        if m.budget == 0 {
            m.encoding = None;
        }
    }
    let result = if m.encoding.is_none() {
        let (tokens, provenance) = counter.scale(input.heuristic);
        let total = add_bounded(tokens, input.flat);
        let detail = input
            .breakdown
            .map(|bd| MeteredBreakdown::default().finish(&m, bd, input.heuristic, tokens, total));
        (
            Count {
                tokens: total,
                provenance,
            },
            detail,
        )
    } else {
        let parts = meter_input(&mut m, input);
        let (mut tokens, mut provenance) = m.total();
        let text_tokens = tokens;
        if m.encoding.is_some() {
            let mut framing = counter.framing();
            if primed {
                framing.reply = 0;
            }
            tokens = add_bounded(tokens, framing.overhead(input.messages, input.names));
            if input.approx && provenance == Provenance::Tokenizer {
                provenance = Provenance::Calibrated;
            }
        }
        let total = add_bounded(tokens, input.flat);
        let detail = input
            .breakdown
            .map(|bd| parts.finish(&m, bd, m.heuristic, text_tokens, total));
        (
            Count {
                tokens: total,
                provenance,
            },
            detail,
        )
    };
    if let Some(b) = budget {
        *b = m.budget;
    }
    result
}

fn meter_input(m: &mut Meter, input: &Input) -> MeteredBreakdown {
    let mut parts = MeteredBreakdown::default();
    for seg in &input.text {
        if input.breakdown.is_none() {
            m.add_segment(&seg.text, seg.rest, seg.heuristic);
        } else {
            parts.add(m, &seg.text, seg.rest, seg.heuristic, seg.category);
        }
    }
    if m.encoding.is_none() {
        return parts;
    }
    for role in &input.roles {
        if input.breakdown.is_none() {
            m.add(role);
        } else {
            parts.add(m, role, 0, -1, Category::Unclassified);
        }
    }
    parts
}
