mod capture;
mod capture_dialects;
mod parser;
mod parser_providers;
mod translator;
mod translator_finish;
mod translator_in;
mod translator_out;

use std::io::Read;

use olp_domain::oif::Event as OifEvent;

use crate::codec::reasoning_visibility;
use crate::wire::{Completion, WireError, WireFormat, WireRequest};

pub use capture::{CaptureError, CaptureStream};
pub use parser::StreamContext;
pub use translator::StreamTranslator;

#[derive(Debug, Clone, Copy)]
pub struct StreamOptions<'a> {
    pub source: WireFormat,
    pub target: WireFormat,
    pub route: &'a str,
    pub max_event: usize,
    pub include_usage: bool,
    pub show_reasoning: bool,
}

pub fn stream_translate<R: Read>(
    source: WireFormat,
    target: WireFormat,
    reader: R,
    max_event: usize,
    route: &str,
    emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
) -> Result<Completion, WireError> {
    let opts = StreamOptions {
        source,
        target,
        route,
        max_event,
        include_usage: true,
        show_reasoning: reasoning_visibility(target, None),
    };
    stream_with_options(opts, reader, emit, None)
}

pub fn stream_for_caller<R: Read>(
    source: WireFormat,
    caller: &WireRequest,
    reader: R,
    max_event: usize,
    route: &str,
    emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    observe: Option<&mut dyn FnMut(OifEvent) -> Result<(), WireError>>,
) -> Result<Completion, WireError> {
    let opts = StreamOptions {
        source,
        target: caller.family,
        route,
        max_event,
        include_usage: caller.include_usage,
        show_reasoning: reasoning_visibility(caller.family, Some(caller)),
    };
    stream_with_options(opts, reader, emit, observe)
}

pub fn stream_with_options<R: Read>(
    opts: StreamOptions<'_>,
    reader: R,
    emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    observe: Option<&mut dyn FnMut(OifEvent) -> Result<(), WireError>>,
) -> Result<Completion, WireError> {
    let native = opts.source == opts.target
        || (opts.source == WireFormat::Gemini && opts.target == WireFormat::GeminiStream);
    let ctx = StreamContext {
        source: opts.source,
        target: opts.target,
        route: opts.route,
        max_event: opts.max_event,
        include_usage: opts.include_usage,
        show_reasoning: opts.show_reasoning,
        native,
    };
    parser::run_stream(&ctx, reader, emit, observe)
}
