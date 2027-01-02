import type { ExportSink } from './api';

type Stream = ExportSink['streams'][number];
type RegularStream = Exclude<Stream, 'focus'>;
export type TraceStream = 'requests' | 'attempts' | 'guardrail_decisions' | 'trace_spans';
export const TRACE_STREAMS: readonly TraceStream[] = ['requests', 'attempts', 'guardrail_decisions', 'trace_spans'];

export function isTraceStream(stream: Stream): stream is TraceStream {
  return (TRACE_STREAMS as readonly string[]).includes(stream);
}

type Storage = 's3' | 'gcs' | 'azure_blob';
export type SinkSettingsDraft =
  | { format: 'json' | 'jsonl' | 'otlp' }
  | { format: 'cloudevents'; ceSource: string }
  | { format: 'csv_gzip'; focusCostBasis: 'cost' | 'charge'; focusStartDate: string }
  | {
      format: 'stripe';
      stripeEvent: string;
      stripeValue: string;
      stripeCustomerKey: string;
      stripeValueKey: string;
      customers: { project: string; customer: string }[];
    };
export type SinkDelivery =
  | { type: 'https'; format: 'json'; streams: RegularStream[] }
  | ({ type: 'https'; streams: ['metering'] } & Extract<SinkSettingsDraft, { format: 'cloudevents' }>)
  | { type: 'otlp_logs'; format: 'otlp'; streams: RegularStream[] }
  | { type: 'otlp_traces'; format: 'otlp'; streams: TraceStream[] }
  | { type: Storage; format: 'jsonl'; streams: RegularStream[] }
  | ({ type: Storage; streams: ['focus'] } & Extract<SinkSettingsDraft, { format: 'csv_gzip' }>)
  | ({ type: 'stripe_meter'; streams: ['metering'] } & Extract<SinkSettingsDraft, { format: 'stripe' }>);

type SinkSettings =
  | { cost_basis: 'cost' | 'charge'; start_date?: string }
  | { source: string }
  | { event_name: string; value: string; customers: Record<string, string>; customer_key?: string; value_key?: string }
  | null;
export type ParsedSinkSettings = { kind: 'valid'; settings: SinkSettings } | { kind: 'invalid'; message: string };

export function newSinkDelivery(type: ExportSink['type'], format?: ExportSink['format']): SinkDelivery {
  switch (type) {
    case 'https':
      return format === 'cloudevents'
        ? { type, format, streams: ['metering'], ceSource: '' }
        : { type, format: 'json', streams: ['requests'] };
    case 'otlp_logs':
      return { type, format: 'otlp', streams: ['requests'] };
    case 'otlp_traces':
      return { type, format: 'otlp', streams: ['requests'] };
    case 'stripe_meter':
      return {
        type,
        format: 'stripe',
        streams: ['metering'],
        stripeEvent: 'olp.charge',
        stripeValue: 'charge',
        stripeCustomerKey: '',
        stripeValueKey: '',
        customers: [{ project: '', customer: '' }]
      };
    default:
      return format === 'csv_gzip'
        ? { type, format, streams: ['focus'], focusCostBasis: 'cost', focusStartDate: '' }
        : { type, format: 'jsonl', streams: ['requests'] };
  }
}

export function changeSinkDelivery(
  delivery: SinkDelivery,
  type: ExportSink['type'],
  format?: ExportSink['format']
): SinkDelivery {
  const next = newSinkDelivery(type, format);
  if (next.format === 'cloudevents' || next.format === 'stripe' || next.format === 'csv_gzip') return next;
  if (next.type === 'otlp_traces') {
    return { ...next, streams: delivery.streams.filter(isTraceStream) };
  }
  return { ...next, streams: delivery.streams.filter((stream): stream is RegularStream => stream !== 'focus') };
}

export function editSinkDelivery(sink: ExportSink): SinkDelivery {
  const settings = sink.settings ?? {};
  const delivery = newSinkDelivery(sink.type, sink.format);
  switch (delivery.format) {
    case 'cloudevents':
      return { ...delivery, ceSource: typeof settings.source === 'string' ? settings.source : '' };
    case 'csv_gzip':
      return {
        ...delivery,
        focusCostBasis: settings.cost_basis === 'charge' ? 'charge' : 'cost',
        focusStartDate: typeof settings.start_date === 'string' ? settings.start_date : ''
      };
    case 'stripe': {
      const customers =
        settings.customers && typeof settings.customers === 'object' && !Array.isArray(settings.customers)
          ? Object.entries(settings.customers).flatMap(([project, customer]) =>
              typeof customer === 'string' ? [{ project, customer }] : []
            )
          : [];
      return {
        ...delivery,
        stripeEvent: typeof settings.event_name === 'string' ? settings.event_name : 'olp.charge',
        stripeValue: typeof settings.value === 'string' ? settings.value : 'charge',
        stripeCustomerKey: typeof settings.customer_key === 'string' ? settings.customer_key : '',
        stripeValueKey: typeof settings.value_key === 'string' ? settings.value_key : '',
        customers: customers.length ? customers : [{ project: '', customer: '' }]
      };
    }
    default:
      if (delivery.type === 'otlp_traces') {
        return { ...delivery, streams: sink.streams.filter(isTraceStream) };
      }
      return { ...delivery, streams: sink.streams.filter((stream): stream is RegularStream => stream !== 'focus') };
  }
}

export function toggleSinkStream(delivery: SinkDelivery, stream: Stream): SinkDelivery {
  if (
    delivery.format === 'cloudevents' ||
    delivery.format === 'stripe' ||
    delivery.format === 'csv_gzip' ||
    stream === 'focus'
  )
    return delivery;
  if (delivery.type === 'otlp_traces') {
    if (!isTraceStream(stream)) return delivery;
    return {
      ...delivery,
      streams: delivery.streams.includes(stream)
        ? delivery.streams.filter((value) => value !== stream)
        : [...delivery.streams, stream]
    };
  }
  return {
    ...delivery,
    streams: delivery.streams.includes(stream)
      ? delivery.streams.filter((value) => value !== stream)
      : [...delivery.streams, stream]
  };
}

export function parseSinkSettings(
  draft: SinkSettingsDraft,
  credential: { editing: boolean; stripeKey: string }
): ParsedSinkSettings {
  switch (draft.format) {
    case 'csv_gzip':
      return {
        kind: 'valid',
        settings: {
          cost_basis: draft.focusCostBasis,
          ...(draft.focusStartDate ? { start_date: draft.focusStartDate } : {})
        }
      };
    case 'cloudevents':
      return { kind: 'valid', settings: draft.ceSource.trim() ? { source: draft.ceSource.trim() } : null };
    case 'stripe': {
      const message = stripeSettingsError(draft, credential);
      if (message) return { kind: 'invalid', message };
      return {
        kind: 'valid',
        settings: {
          event_name: draft.stripeEvent.trim(),
          value: draft.stripeValue,
          customers: Object.fromEntries(
            draft.customers
              .filter((row) => row.project && row.customer.trim())
              .map((row) => [row.project, row.customer.trim()])
          ),
          ...(draft.stripeCustomerKey.trim() ? { customer_key: draft.stripeCustomerKey.trim() } : {}),
          ...(draft.stripeValueKey.trim() ? { value_key: draft.stripeValueKey.trim() } : {})
        }
      };
    }
    default:
      return { kind: 'valid', settings: null };
  }
}

function stripeSettingsError(
  draft: Extract<SinkSettingsDraft, { format: 'stripe' }>,
  credential: { editing: boolean; stripeKey: string }
): string {
  if (!credential.editing && !credential.stripeKey.trim())
    return 'A restricted API key is required for a new Stripe meter sink.';
  if (!draft.stripeEvent.trim()) return 'Enter a Stripe event name.';
  const rows = draft.customers.filter((row) => row.project || row.customer.trim());
  if (rows.some((row) => !row.project)) return 'Every customer mapping needs a project.';
  if (rows.some((row) => !row.customer.trim())) return 'Every customer mapping needs a customer ID.';
  return '';
}

/** `patch` changes only the parts in `value`; the rest of the stored credential stays. */
export type SinkCredentialChange =
  { kind: 'keep' } | { kind: 'clear' } | { kind: 'replace' | 'patch'; value: Record<string, unknown> };

export function parseSinkCredential(input: {
  clear: boolean;
  type: ExportSink['type'];
  stripeKey: string;
  json: string;
}): { kind: 'valid'; change: SinkCredentialChange } | { kind: 'invalid'; message: string } {
  if (input.clear) return { kind: 'valid', change: { kind: 'clear' } };
  if (input.type === 'stripe_meter')
    return {
      kind: 'valid',
      change: input.stripeKey.trim()
        ? { kind: 'replace', value: { api_key: input.stripeKey.trim() } }
        : { kind: 'keep' }
    };
  if (!input.json.trim()) return { kind: 'valid', change: { kind: 'keep' } };
  try {
    const value: unknown = JSON.parse(input.json);
    if (typeof value !== 'object' || value === null || Array.isArray(value))
      return { kind: 'invalid', message: 'Credential JSON must be an object.' };
    return { kind: 'valid', change: { kind: 'replace', value: Object.fromEntries(Object.entries(value)) } };
  } catch {
    return { kind: 'invalid', message: 'Credential JSON is not valid JSON.' };
  }
}
