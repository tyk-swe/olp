import type { CapturePolicy, ExportSink, FocusDataset } from '../api';

export function exportSink(overrides: Partial<ExportSink> = {}): ExportSink {
  return {
    export_sink_id: '00000000-0000-4000-8000-000000000010',
    name: 'Audit archive',
    project_id: null,
    type: 'https',
    destination: 'https://export.example.test/audit',
    streams: ['audit'],
    format: 'json',
    filter: null,
    enabled: true,
    credential_configured: false,
    etag: '00000000-0000-4000-8000-000000000011',
    status: [],
    ...overrides
  };
}

export function capturePolicy(overrides: Partial<CapturePolicy> = {}): CapturePolicy {
  return {
    id: '00000000-0000-4000-8000-000000000020',
    project_id: null,
    route_slug: null,
    sink: '00000000-0000-4000-8000-000000000021',
    sample_ratio: '0.5',
    include: ['input'],
    redact: [],
    key_ids: [],
    end_user_digests: [],
    max_bytes: 1024,
    enabled: true,
    expires_at: '2030-01-01T00:00:00Z',
    etag: '00000000-0000-4000-8000-000000000022',
    ...overrides
  };
}

export function focusDataset(overrides: Partial<FocusDataset> = {}): FocusDataset {
  return {
    charge_date: '2026-01-01',
    revision: 1,
    generated_at: null,
    delivered_at: null,
    row_count: null,
    part_count: null,
    billed_cost: null,
    effective_cost: null,
    attempts: 0,
    last_error_code: null,
    current: false,
    commitment_totals: null,
    ...overrides
  };
}
