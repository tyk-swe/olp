import { describe, expect, it } from 'vitest';
import { mediaTimeline } from './mediaTimeline';
import {
  MEDIA_JOB_POLL_INTERVAL,
  mediaJobPending,
  mediaJobPollInterval,
  mediaJobProblem,
  mediaJobUrl,
  type MediaJobForm
} from './mediaJobListState';

const id = '123e4567-e89b-12d3-a456-426614174000';
const blank = mediaJobUrl.state(new URLSearchParams());

describe('media job filters', () => {
  it.each([
    [{ jobState: 'unknown' }, 'Unknown media-job state: unknown'],
    [{ lifecycle: 'unknown' }, 'Unknown media-job lifecycle: unknown'],
    [
      { createdAfter: '2025-04-02T00:00', createdBefore: '2025-04-01T00:00' },
      'Created before must be later than created after.'
    ]
  ] satisfies [Partial<MediaJobForm>, string][])('rejects invalid filters %o', (fields, error) => {
    expect(mediaJobProblem({ ...blank, ...fields })).toBe(error);
  });
});

describe('media job polling', () => {
  it.each([
    [{ state: 'queued', lifecycle: 'active' }, true],
    [{ state: 'running', lifecycle: 'active' }, true],
    [{ state: 'succeeded', lifecycle: 'creating' }, true],
    [{ state: 'failed', lifecycle: 'create_ambiguous' }, true],
    [{ state: 'failed', lifecycle: 'create_cleanup_pending' }, true],
    [{ state: 'succeeded', lifecycle: 'delete_pending' }, true],
    [{ state: 'succeeded', lifecycle: 'active' }, false],
    [{ state: 'cancelled', lifecycle: 'deleted' }, false]
  ])('polls pending or reconciling jobs %#', (job, pending) => {
    expect(mediaJobPending(job)).toBe(pending);
    const interval = mediaJobPollInterval(pending);
    if (pending) {
      expect(interval).toBe(MEDIA_JOB_POLL_INTERVAL);
      expect(mediaJobPollInterval(pending, true)).toBe(false);
    } else {
      expect(interval).toBe(false);
      expect(mediaJobPollInterval(pending, true)).toBe(false);
    }
  });
});

describe('media job timeline', () => {
  it.each([
    ['2026-01-01T12:00:00Z', '2026-01-01T12:00:00.1Z', '2026-01-01T12:00:00.2Z'],
    ['2026-01-01T12:00:00.1Z', '2026-01-01T12:00:00.11Z', '2026-01-01T12:00:00.12Z'],
    ['2026-01-01T12:00:00.10001Z', '2026-01-01T12:00:00.100011Z', '2026-01-01T12:00:00.100012Z'],
    ['2026-01-01T13:00:00+01:00', '2026-01-01T12:00:00.5Z', '2026-01-01T12:00:01Z']
  ])('orders recorded milestones by instant from %s through %s to %s', (created, completed, checked) => {
    const job = {
      id,
      api_key_id: id,
      provider_id: id,
      provider_name: 'Fixture provider',
      provider_model: 'fixture-model',
      route: 'fixture-route',
      surface: 'openai',
      operation: 'video',
      state: 'succeeded' as const,
      lifecycle: 'active' as const,
      content_available: false,
      etag: 'fixture-etag',
      created_at: created,
      completed_at: completed,
      last_polled_at: checked,
      updated_at: checked
    };

    expect(mediaTimeline(job).recorded.map(({ label, at }) => ({ label, at }))).toEqual([
      { label: 'OLP record created', at: created },
      { label: 'Terminal state recorded', at: completed },
      { label: 'Last provider status check', at: checked },
      { label: 'Last metadata update', at: checked }
    ]);
  });
});
