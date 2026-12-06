use serde::{Deserialize, Serialize};

use super::estimate::{MAX_TOKENS, Meter, add_bounded};

#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord)]
pub(crate) enum Category {
    Unclassified = 0,
    Instructions = 1,
    Conversation = 2,
    ToolSchemas = 3,
    ToolCallsResults = 4,
    Media = 5,
}

pub(crate) const CATEGORY_COUNT: usize = 6;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Default, Serialize, Deserialize)]
pub struct Breakdown {
    pub instructions: i64,
    pub conversation: i64,
    pub tool_schemas: i64,
    pub tool_calls_results: i64,
    pub media: i64,
    pub unclassified: i64,
}

impl Breakdown {
    pub fn with_remainder(mut self, tokens: i64) -> Self {
        self.unclassified = tokens
            - self.instructions
            - self.conversation
            - self.tool_schemas
            - self.tool_calls_results
            - self.media;
        self
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub(crate) struct CategoryCounts(pub [i64; CATEGORY_COUNT]);

impl CategoryCounts {
    pub(crate) fn breakdown(self, total: i64) -> Breakdown {
        let mut assigned = [0i64; CATEGORY_COUNT];
        let mut remaining = total;
        for (slot, &count) in assigned[1..].iter_mut().zip(self.0[1..].iter()) {
            *slot = count.min(remaining);
            remaining -= *slot;
        }
        Breakdown {
            instructions: assigned[Category::Instructions as usize],
            conversation: assigned[Category::Conversation as usize],
            tool_schemas: assigned[Category::ToolSchemas as usize],
            tool_calls_results: assigned[Category::ToolCallsResults as usize],
            media: assigned[Category::Media as usize],
            unclassified: remaining,
        }
    }

    pub(crate) fn plus(self, other: Self) -> Self {
        let mut sum = [0i64; CATEGORY_COUNT];
        for (dst, (&a, &b)) in sum.iter_mut().zip(self.0.iter().zip(other.0.iter())) {
            *dst = add_bounded(a, b);
        }
        Self(sum)
    }
}

pub(crate) fn distribute(total: i64, weight: i64, weights: CategoryCounts) -> CategoryCounts {
    let mut counts = [0i64; CATEGORY_COUNT];
    if weight <= 0 || total <= 0 {
        return CategoryCounts(counts);
    }
    let mut cumulative = 0i64;
    let mut previous = 0u128;
    let weight_u = u128::try_from(weight).unwrap_or(1);
    let total_u = u128::try_from(total).unwrap_or(0);
    for (slot, &value) in counts.iter_mut().zip(weights.0.iter()) {
        cumulative = add_bounded(cumulative, value).min(weight);
        let cum_u = u128::try_from(cumulative.max(0)).unwrap_or(0);
        let tokens = (cum_u * total_u) / weight_u;
        *slot = i64::try_from(tokens.saturating_sub(previous)).unwrap_or(MAX_TOKENS);
        previous = tokens;
    }
    CategoryCounts(counts)
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub(crate) struct InputBreakdown {
    pub heuristic: CategoryCounts,
    pub overflow: CategoryCounts,
    pub flat: CategoryCounts,
}

#[derive(Debug, Clone, Copy, Default)]
pub(crate) struct MeteredBreakdown {
    pub exact: CategoryCounts,
    pub tail: CategoryCounts,
}

impl MeteredBreakdown {
    pub(crate) fn add(
        &mut self,
        m: &mut Meter,
        text: &str,
        rest: i64,
        heuristic: i64,
        part: Category,
    ) {
        let before_tokens = m.tokens;
        let before_tail = m.tail_bytes;
        m.add_segment(text, rest, heuristic);
        self.exact.0[part as usize] += m.tokens - before_tokens;
        if !text.is_empty() {
            self.tail.0[part as usize] += m.tail_bytes - before_tail;
        }
    }

    pub(crate) fn finish(
        self,
        m: &Meter,
        input: InputBreakdown,
        heuristic: i64,
        tokens: i64,
        total: i64,
    ) -> Breakdown {
        if m.encoding.is_none() {
            return input
                .flat
                .plus(distribute(tokens, heuristic, input.heuristic))
                .breakdown(total);
        }
        let tail = distribute(
            tokens - m.tokens,
            m.tail_bytes,
            self.tail.plus(input.overflow),
        );
        self.exact.plus(tail).plus(input.flat).breakdown(total)
    }
}
