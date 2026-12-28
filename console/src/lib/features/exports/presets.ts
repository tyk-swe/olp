import type { ExportSink } from './api';
import type { SinkCredentialChange } from './sinkSettings';

type RegularStream = Exclude<ExportSink['streams'][number], 'focus'>;

export type ExportSinkPresetId =
  'custom' | 'langfuse' | 'datadog' | 'arize_phoenix' | 'grafana_cloud' | 'signoz' | 'https_webhook';

export type PresetRegion = { id: string; label: string; endpoint: string };

export type PresetCredentialField = { key: string; label: string; secret: boolean; placeholder: string; hint?: string };

export type ExportSinkPreset = {
  id: ExportSinkPresetId;
  label: string;
  description: string;
  type?: ExportSink['type'];
  format?: ExportSink['format'];
  defaultStreams?: RegularStream[];
  regions?: PresetRegion[];
  fields: PresetCredentialField[];
  compile?: (
    values: Record<string, string>
  ) => { kind: 'keep' } | { kind: 'replace'; value: Record<string, unknown> } | { kind: 'invalid'; message: string };
};

function encodeBase64(value: string): string {
  const bytes = new TextEncoder().encode(value);
  let binary = '';
  for (const byte of bytes) binary += String.fromCharCode(byte);
  return btoa(binary);
}

function compileBasicAuth(
  values: Record<string, string>,
  userKey: string,
  userLabel: string,
  passKey: string,
  passLabel: string
): ReturnType<NonNullable<ExportSinkPreset['compile']>> {
  const user = (values[userKey] ?? '').trim();
  const pass = (values[passKey] ?? '').trim();
  if (!user && !pass) return { kind: 'keep' };
  if (!user || !pass) return { kind: 'invalid', message: `Enter both ${userLabel} and ${passLabel}.` };
  return { kind: 'replace', value: { headers: { Authorization: `Basic ${encodeBase64(`${user}:${pass}`)}` } } };
}

function compileSingleHeader(
  values: Record<string, string>,
  fieldKey: string,
  headerName: string,
  prefix = ''
): ReturnType<NonNullable<ExportSinkPreset['compile']>> {
  const raw = (values[fieldKey] ?? '').trim();
  if (!raw) return { kind: 'keep' };
  return { kind: 'replace', value: { headers: { [headerName]: `${prefix}${raw}` } } };
}

function compileHttpsWebhook(values: Record<string, string>): ReturnType<NonNullable<ExportSinkPreset['compile']>> {
  const signingSecret = (values.signing_secret ?? '').trim();
  const authorization = (values.authorization ?? '').trim();
  if (!signingSecret && !authorization) return { kind: 'keep' };
  if (signingSecret && signingSecret.length < 16)
    return { kind: 'invalid', message: 'Signing secret must be at least 16 characters.' };
  return {
    kind: 'replace',
    value: {
      ...(signingSecret ? { signing_secret: signingSecret } : {}),
      ...(authorization ? { headers: { Authorization: authorization } } : {})
    }
  };
}

export const EXPORT_SINK_PRESETS: ExportSinkPreset[] = [
  {
    id: 'custom',
    label: 'Custom',
    description:
      'Configure transport, format, endpoint URL, and structured credential fields (with optional JSON editing) manually.',
    fields: []
  },
  {
    id: 'langfuse',
    label: 'Langfuse',
    description: 'Export OTLP traces to Langfuse using HTTP Basic authentication with project keys.',
    type: 'otlp_traces',
    format: 'otlp',
    defaultStreams: ['requests', 'attempts', 'trace_spans'],
    regions: [
      { id: 'eu', label: 'EU Cloud', endpoint: 'https://cloud.langfuse.com/api/public/otel/v1/traces' },
      { id: 'us', label: 'US Cloud', endpoint: 'https://us.cloud.langfuse.com/api/public/otel/v1/traces' },
      { id: 'self_hosted', label: 'Self-hosted', endpoint: 'https://langfuse.example.com/api/public/otel/v1/traces' }
    ],
    fields: [
      { key: 'public_key', label: 'Public key', secret: false, placeholder: 'pk-lf-…' },
      { key: 'secret_key', label: 'Secret key', secret: true, placeholder: 'sk-lf-…' }
    ],
    compile: (values) => compileBasicAuth(values, 'public_key', 'Public key', 'secret_key', 'Secret key')
  },
  {
    id: 'datadog',
    label: 'Datadog',
    description: 'Export OTLP traces to Datadog OTLP intake authenticated with DD-API-KEY.',
    type: 'otlp_traces',
    format: 'otlp',
    defaultStreams: ['requests', 'attempts', 'guardrail_decisions'],
    regions: [
      { id: 'us1', label: 'US1 (datadoghq.com)', endpoint: 'https://otlp.datadoghq.com/v1/traces' },
      { id: 'us3', label: 'US3 (us3.datadoghq.com)', endpoint: 'https://otlp.us3.datadoghq.com/v1/traces' },
      { id: 'us5', label: 'US5 (us5.datadoghq.com)', endpoint: 'https://otlp.us5.datadoghq.com/v1/traces' },
      { id: 'eu', label: 'EU (datadoghq.eu)', endpoint: 'https://otlp.datadoghq.eu/v1/traces' },
      { id: 'ap1', label: 'AP1 (ap1.datadoghq.com)', endpoint: 'https://otlp.ap1.datadoghq.com/v1/traces' }
    ],
    fields: [{ key: 'api_key', label: 'API key', secret: true, placeholder: 'Datadog API key' }],
    compile: (values) => compileSingleHeader(values, 'api_key', 'DD-API-KEY')
  },
  {
    id: 'arize_phoenix',
    label: 'Arize Phoenix',
    description: 'Export OTLP traces to Arize Phoenix Cloud or a self-hosted Phoenix collector.',
    type: 'otlp_traces',
    format: 'otlp',
    defaultStreams: ['requests', 'attempts', 'trace_spans'],
    regions: [
      { id: 'cloud', label: 'Phoenix Cloud', endpoint: 'https://app.phoenix.arize.com/v1/traces' },
      { id: 'self_hosted', label: 'Self-hosted', endpoint: 'https://phoenix.example.com/v1/traces' }
    ],
    fields: [
      { key: 'api_key', label: 'API key', secret: true, placeholder: 'Phoenix API key (optional for self-hosted)' }
    ],
    compile: (values) => compileSingleHeader(values, 'api_key', 'Authorization', 'Bearer ')
  },
  {
    id: 'grafana_cloud',
    label: 'Grafana Cloud',
    description: 'Export OTLP traces to Grafana Cloud OTLP gateway with instance ID and API token.',
    type: 'otlp_traces',
    format: 'otlp',
    defaultStreams: ['requests', 'attempts', 'trace_spans'],
    regions: [
      {
        id: 'prod-us-east-0',
        label: 'US East (prod-us-east-0)',
        endpoint: 'https://otlp-gateway-prod-us-east-0.grafana.net/otlp/v1/traces'
      },
      {
        id: 'prod-us-central-0',
        label: 'US Central (prod-us-central-0)',
        endpoint: 'https://otlp-gateway-prod-us-central-0.grafana.net/otlp/v1/traces'
      },
      {
        id: 'prod-eu-west-0',
        label: 'EU West (prod-eu-west-0)',
        endpoint: 'https://otlp-gateway-prod-eu-west-0.grafana.net/otlp/v1/traces'
      },
      {
        id: 'prod-ap-south-0',
        label: 'AP South (prod-ap-south-0)',
        endpoint: 'https://otlp-gateway-prod-ap-south-0.grafana.net/otlp/v1/traces'
      }
    ],
    fields: [
      { key: 'instance_id', label: 'Instance ID', secret: false, placeholder: '123456' },
      { key: 'api_token', label: 'API token', secret: true, placeholder: 'glc_…' }
    ],
    compile: (values) => compileBasicAuth(values, 'instance_id', 'Instance ID', 'api_token', 'API token')
  },
  {
    id: 'signoz',
    label: 'SigNoz',
    description: 'Export OTLP traces to SigNoz Cloud or self-hosted SigNoz using an ingestion key.',
    type: 'otlp_traces',
    format: 'otlp',
    defaultStreams: ['requests', 'attempts', 'trace_spans'],
    regions: [
      { id: 'us', label: 'US Cloud', endpoint: 'https://ingest.us.signoz.cloud:443/v1/traces' },
      { id: 'eu', label: 'EU Cloud', endpoint: 'https://ingest.eu.signoz.cloud:443/v1/traces' },
      { id: 'in', label: 'IN Cloud', endpoint: 'https://ingest.in.signoz.cloud:443/v1/traces' },
      { id: 'self_hosted', label: 'Self-hosted', endpoint: 'https://signoz.example.com/v1/traces' }
    ],
    fields: [{ key: 'ingestion_key', label: 'Ingestion key', secret: true, placeholder: 'SigNoz ingestion key' }],
    compile: (values) => compileSingleHeader(values, 'ingestion_key', 'signoz-ingestion-key')
  },
  {
    id: 'https_webhook',
    label: 'HTTPS Webhook',
    description: 'Send JSON webhook events with HMAC signing and an optional Authorization header.',
    type: 'https',
    format: 'json',
    defaultStreams: ['requests', 'attempts'],
    fields: [
      {
        key: 'signing_secret',
        label: 'Signing secret',
        secret: true,
        placeholder: 'At least 16 characters',
        hint: 'Signs deliveries in X-OLP-Signature.'
      },
      { key: 'authorization', label: 'Authorization header', secret: true, placeholder: 'Bearer … (optional)' }
    ],
    compile: compileHttpsWebhook
  }
];

export function isPresetId(value: string): value is ExportSinkPresetId {
  return EXPORT_SINK_PRESETS.some((preset) => preset.id === value);
}

export function findPreset(id: ExportSinkPresetId): ExportSinkPreset {
  return EXPORT_SINK_PRESETS.find((preset) => preset.id === id) ?? EXPORT_SINK_PRESETS[0];
}

export function emptyPresetFields(preset: ExportSinkPreset): Record<string, string> {
  return Object.fromEntries(preset.fields.map((field) => [field.key, '']));
}

export function regionEndpointForSink(endpoint: string, type: ExportSink['type']): string {
  return type === 'otlp_logs' ? endpoint.replace(/\/v1\/traces$/, '/v1/logs') : endpoint;
}

function presetMatchesSink(preset: ExportSinkPreset, sink: ExportSink): boolean {
  if (preset.format !== sink.format) return false;
  return preset.type === sink.type || (preset.type === 'otlp_traces' && sink.type === 'otlp_logs');
}

export function compatiblePresets(sink: ExportSink | null): ExportSinkPreset[] {
  if (!sink) return EXPORT_SINK_PRESETS;
  return EXPORT_SINK_PRESETS.filter((preset) => preset.id === 'custom' || presetMatchesSink(preset, sink));
}

export function detectPreset(sink: ExportSink): { preset: ExportSinkPresetId; region: string } {
  const destination = sink.destination.toLowerCase();
  for (const preset of EXPORT_SINK_PRESETS) {
    if (preset.id === 'custom' || !presetMatchesSink(preset, sink)) continue;
    for (const region of preset.regions ?? []) {
      const expected = regionEndpointForSink(region.endpoint, sink.type).toLowerCase();
      if (destination === expected) return { preset: preset.id, region: region.id };
    }
  }
  if ((sink.type === 'otlp_traces' || sink.type === 'otlp_logs') && sink.format === 'otlp') {
    if (destination.includes('langfuse')) return { preset: 'langfuse', region: 'self_hosted' };
    if (destination.includes('datadoghq')) return { preset: 'datadog', region: 'us1' };
    if (destination.includes('phoenix.arize')) return { preset: 'arize_phoenix', region: 'cloud' };
    if (destination.includes('grafana.net')) return { preset: 'grafana_cloud', region: 'prod-us-east-0' };
    if (destination.includes('signoz')) return { preset: 'signoz', region: 'self_hosted' };
  }
  return { preset: 'custom', region: '' };
}

export function compilePresetCredential(input: {
  preset: ExportSinkPresetId;
  clear: boolean;
  fields: Record<string, string>;
}): { kind: 'valid'; change: SinkCredentialChange } | { kind: 'invalid'; message: string } {
  if (input.clear) return { kind: 'valid', change: { kind: 'clear' } };
  const preset = findPreset(input.preset);
  if (!preset.compile) return { kind: 'valid', change: { kind: 'keep' } };
  const compiled = preset.compile(input.fields);
  if (compiled.kind === 'invalid') return compiled;
  return { kind: 'valid', change: compiled };
}
