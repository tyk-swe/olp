import type { Sink } from '../api';

export function signedSink(overrides: Partial<Sink> = {}): Sink {
  return {
    id: 'sink',
    etag: 'version',
    name: 'Signed facts',
    type: 'https',
    project_id: null,
    destination: 'https://export.example.test/facts',
    streams: ['requests'],
    enabled: true,
    has_credential: false,
    retired_at: null,
    delivery: { delivered: 0, failed: 0, expired: 0, last_delivered_at: null },
    ...overrides
  };
}
