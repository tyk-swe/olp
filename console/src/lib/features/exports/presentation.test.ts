import { afterEach, describe, expect, it, vi } from 'vitest';
import { exportSink, focusDataset } from './test/fixtures';
import {
  captureSinkOptionLabel,
  exportErrorLabel,
  focusDatasetStatus,
  sinkSettingsSummary,
  sinkTypeAndFormatLabel,
  streamState,
  streamStatuses
} from './presentation';

const sink = exportSink();

afterEach(() => vi.useRealTimers());

describe('export sink presentation', () => {
  it('shows stream status for pending deliveries and failures', () => {
    const status = [{ stream: 'audit', pending: 2, pending_error_codes: ['timeout'] }];
    expect(streamStatuses({ ...sink, status })).toEqual(status);
    expect(streamStatuses(sink)).toEqual([]);
    expect(streamState({})).toBe('unknown');
    expect(streamState({ pending: 0, pending_error_codes: ['old-error'] })).toBe('idle');
    expect(streamState({ pending: 2 })).toBe('pending');
    expect(streamState(status[0])).toBe('failing');
  });

  it('deduplicates identical OTLP type and format labels while preserving distinct pairs', () => {
    expect(sinkTypeAndFormatLabel({ type: 'otlp_logs', format: 'otlp' })).toBe('OTLP logs');
    expect(sinkTypeAndFormatLabel({ type: 'otlp_traces', format: 'otlp' })).toBe('OTLP traces');
    expect(sinkTypeAndFormatLabel({ type: 'https', format: 'json' })).toBe('HTTPS · JSON');
    expect(sinkTypeAndFormatLabel({ type: 'https', format: 'cloudevents' })).toBe('HTTPS · CloudEvents');
    expect(sinkTypeAndFormatLabel({ type: 'azure_blob', format: 'csv_gzip' })).toBe(
      'Azure Blob · FOCUS 1.4 (gzip CSV)'
    );
    expect(sinkTypeAndFormatLabel({ type: 's3', format: 'jsonl' })).toBe('S3 · JSON Lines');
    expect(sinkTypeAndFormatLabel({ type: 'stripe_meter', format: 'stripe' })).toBe(
      'Stripe meter · Stripe meter events'
    );
  });

  it('formats capture sink options with human-readable type labels', () => {
    expect(captureSinkOptionLabel({ name: 'Langfuse', type: 'otlp_traces' })).toBe('Langfuse (OTLP traces)');
    expect(captureSinkOptionLabel({ name: 'Archive', type: 'azure_blob' })).toBe('Archive (Azure Blob)');
    expect(captureSinkOptionLabel({ name: 'Logs', type: 'otlp_logs' })).toBe('Logs (OTLP logs)');
    expect(captureSinkOptionLabel({ name: 'Webhook', type: 'https' })).toBe('Webhook (HTTPS)');
  });

  it('maps export delivery and FOCUS error codes to concise labels with a stateTitle fallback', () => {
    expect(exportErrorLabel('endpoint')).toBe('Destination URL rejected');
    expect(exportErrorLabel('credential')).toBe('Invalid credentials');
    expect(exportErrorLabel('timeout')).toBe('Destination timed out');
    expect(exportErrorLabel('network')).toBe('Network unreachable');
    expect(exportErrorLabel('status')).toBe('HTTP error response');
    expect(exportErrorLabel('otlp_response')).toBe('Unreadable OTLP response');
    expect(exportErrorLabel('otlp_rejected')).toBe('OTLP payload rejected');
    expect(exportErrorLabel('authentication')).toBe('Authentication failed');
    expect(exportErrorLabel('unmapped')).toBe('Record mapping failed');
    expect(exportErrorLabel('generation')).toBe('Dataset generation failed');
    expect(exportErrorLabel('evidence_unavailable')).toBe('Evidence unavailable');
    expect(exportErrorLabel('custom_retry_exhausted')).toBe('Custom retry exhausted');
    expect(exportErrorLabel('   ')).toBe('Unknown error');
  });

  it('formats FOCUS dataset status using human-readable error labels', () => {
    expect(focusDatasetStatus(focusDataset({ last_error_code: 'generation' }))).toBe('Dataset generation failed');
    expect(focusDatasetStatus(focusDataset({ last_error_code: 'authentication' }))).toBe('Authentication failed');
    expect(focusDatasetStatus(focusDataset({ last_error_code: 'future_failure' }))).toBe('Future failure');
    expect(focusDatasetStatus(focusDataset({ current: true }))).toBe('Current');
    expect(focusDatasetStatus(focusDataset({ current: false }))).toBe('Restatement pending');
  });

  it('summarizes the settings relevant to each delivery format', () => {
    expect(sinkSettingsSummary(sink)).toBe('');
    expect(
      sinkSettingsSummary({ ...sink, format: 'csv_gzip', settings: { cost_basis: 'charge', start_date: '2026-01-01' } })
    ).toBe('Cost basis: charge · from 2026-01-01');
    expect(sinkSettingsSummary({ ...sink, format: 'csv_gzip' })).toBe('Cost basis: cost');
    expect(sinkSettingsSummary({ ...sink, format: 'cloudevents', settings: { source: 'gateway' } })).toBe(
      'Source: gateway'
    );
    expect(
      sinkSettingsSummary({
        ...sink,
        format: 'stripe',
        settings: { event_name: 'tokens', value: 'amount', customers: { first: 'customer-1' } }
      })
    ).toBe('Meter: tokens (amount) · 1 customer');
    expect(sinkSettingsSummary({ ...sink, format: 'stripe', settings: {} })).toBe('Meter:  () · 0 customers');
  });
});
