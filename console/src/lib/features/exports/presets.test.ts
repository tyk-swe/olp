import { describe, expect, it } from 'vitest';
import { compilePresetCredential, compatiblePresets, detectPreset, EXPORT_SINK_PRESETS, findPreset } from './presets';
import { exportSink } from './test/fixtures';

describe('export sink vendor presets', () => {
  it('includes Custom plus required observability vendor presets', () => {
    const ids = EXPORT_SINK_PRESETS.map((preset) => preset.id);
    expect(ids).toEqual(
      expect.arrayContaining([
        'custom',
        'langfuse',
        'datadog',
        'arize_phoenix',
        'grafana_cloud',
        'signoz',
        'https_webhook'
      ])
    );
  });

  it('compiles Langfuse Basic auth headers from public and secret keys', () => {
    const result = compilePresetCredential({
      preset: 'langfuse',
      clear: false,
      fields: { public_key: 'pk-lf-123', secret_key: 'sk-lf-456' }
    });
    expect(result).toEqual({
      kind: 'valid',
      change: { kind: 'replace', value: { headers: { Authorization: `Basic ${btoa('pk-lf-123:sk-lf-456')}` } } }
    });

    const partial = compilePresetCredential({
      preset: 'langfuse',
      clear: false,
      fields: { public_key: 'pk-lf-123', secret_key: '' }
    });
    expect(partial).toEqual({ kind: 'invalid', message: 'Enter both Public key and Secret key.' });
  });

  it('compiles Datadog, Arize Phoenix, Grafana Cloud, and SigNoz OTLP header credentials', () => {
    expect(compilePresetCredential({ preset: 'datadog', clear: false, fields: { api_key: 'dd-key-1' } })).toEqual({
      kind: 'valid',
      change: { kind: 'replace', value: { headers: { 'DD-API-KEY': 'dd-key-1' } } }
    });

    expect(
      compilePresetCredential({ preset: 'arize_phoenix', clear: false, fields: { api_key: 'phx-key-1' } })
    ).toEqual({
      kind: 'valid',
      change: { kind: 'replace', value: { headers: { Authorization: 'Bearer phx-key-1' } } }
    });

    expect(
      compilePresetCredential({
        preset: 'grafana_cloud',
        clear: false,
        fields: { instance_id: '98765', api_token: 'glc_secret' }
      })
    ).toEqual({
      kind: 'valid',
      change: { kind: 'replace', value: { headers: { Authorization: `Basic ${btoa('98765:glc_secret')}` } } }
    });

    expect(compilePresetCredential({ preset: 'signoz', clear: false, fields: { ingestion_key: 'sig-key-1' } })).toEqual(
      { kind: 'valid', change: { kind: 'replace', value: { headers: { 'signoz-ingestion-key': 'sig-key-1' } } } }
    );
  });

  it('compiles HTTPS webhook signing_secret and headers with length validation', () => {
    expect(
      compilePresetCredential({
        preset: 'https_webhook',
        clear: false,
        fields: { signing_secret: 'short', authorization: '' }
      })
    ).toEqual({ kind: 'invalid', message: 'Signing secret must be at least 16 characters.' });

    expect(
      compilePresetCredential({
        preset: 'https_webhook',
        clear: false,
        fields: { signing_secret: '1234567890abcdef', authorization: 'Bearer abc' }
      })
    ).toEqual({
      kind: 'valid',
      change: {
        kind: 'replace',
        value: { signing_secret: '1234567890abcdef', headers: { Authorization: 'Bearer abc' } }
      }
    });
  });

  it('keeps or clears credentials cleanly when editing', () => {
    expect(compilePresetCredential({ preset: 'datadog', clear: false, fields: { api_key: '' } })).toEqual({
      kind: 'valid',
      change: { kind: 'keep' }
    });
    expect(compilePresetCredential({ preset: 'datadog', clear: true, fields: { api_key: 'ignored' } })).toEqual({
      kind: 'valid',
      change: { kind: 'clear' }
    });
  });

  it('detects matching presets and filters compatible presets for existing sinks', () => {
    const datadogEu = exportSink({
      type: 'otlp_logs',
      format: 'otlp',
      destination: 'https://otlp.datadoghq.eu/v1/logs'
    });
    expect(detectPreset(datadogEu)).toEqual({ preset: 'datadog', region: 'eu' });
    expect(compatiblePresets(datadogEu).map((p) => p.id)).toContain('datadog');
    expect(compatiblePresets(datadogEu).map((p) => p.id)).not.toContain('https_webhook');
    expect(findPreset('langfuse').regions?.[0].endpoint).toBe('https://cloud.langfuse.com/api/public/otel/v1/logs');
  });
});
