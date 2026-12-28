import { describe, expect, it } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { mountWithState } from '#test/mount.js';
import type { MediaJob } from './api.js';
import MediaJobDetail from './MediaJobDetail.svelte';

function makeJob(overrides: Partial<MediaJob> = {}): MediaJob {
  return {
    id: 'job-123',
    upstream_job_id: 'upstream-456',
    api_key_id: 'key-1',
    content_available: false,
    etag: 'etag-1',
    surface: 'openai',
    route: 'videos/prod',
    operation: 'video',
    provider_id: 'prov-1',
    provider_name: 'OpenAI Primary',
    provider_model: 'sora-2',
    state: 'running',
    lifecycle: 'active',
    progress_percent: 40,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:01:00Z',
    ...overrides
  };
}

function mountDetail(job: MediaJob) {
  return mountWithState(
    MediaJobDetail,
    {
      job,
      canOperate: false,
      actionBusy: null,
      actionError: null,
      downloadVariant: 'video',
      onDownload: () => {},
      onRefresh: () => {},
      onRemove: () => {}
    },
    { attach: true }
  );
}

describe('MediaJobDetail', () => {
  it('resolves API key and provider links with copy controls while keeping job IDs monospace', async () => {
    serve(
      (request) => {
        if (new URL(request.url).pathname === '/api/v1/api-keys')
          return json({ items: [{ id: 'key-1', name: 'Media Worker Key' }] });
        return json({ items: [] });
      },
      ['read']
    );

    const { target } = mountDetail(makeJob());

    await eventually(() => {
      const keyLink = target.querySelector<HTMLAnchorElement>('a[href="/keys/key-1"]');
      expect(keyLink?.textContent?.trim()).toBe('Media Worker Key');
    });

    const providerLinks = [...target.querySelectorAll<HTMLAnchorElement>('a[href="/providers/prov-1"]')];
    expect(providerLinks.length).toBeGreaterThanOrEqual(1);
    expect(providerLinks[0].textContent?.trim()).toBe('OpenAI Primary');

    expect(target.querySelector('button[aria-label="Copy API key ID key-1"]')).not.toBeNull();
    expect(target.querySelector('button[aria-label="Copy provider ID prov-1"]')).not.toBeNull();

    const codeTexts = [...target.querySelectorAll('code')].map((el) => el.textContent?.trim());
    expect(codeTexts).toContain('job-123');
    expect(codeTexts).toContain('upstream-456');
  });

  it('falls back to raw IDs when the API key or provider is deleted or unresolved', async () => {
    serve(() => json({ items: [] }), ['read']);

    const { target } = mountDetail(
      makeJob({ api_key_id: 'key-deleted', provider_id: 'prov-deleted', provider_name: '' })
    );

    await eventually(() => {
      const keyLink = target.querySelector<HTMLAnchorElement>('a[href="/keys/key-deleted"]');
      expect(keyLink?.textContent?.trim()).toBe('key-deleted');
      expect(keyLink?.classList.contains('mono')).toBe(true);
    });

    const providerLink = target.querySelector<HTMLAnchorElement>('a[href="/providers/prov-deleted"]');
    expect(providerLink?.textContent?.trim()).toBe('prov-deleted');
    expect(providerLink?.classList.contains('mono')).toBe(true);
    expect(target.querySelector('button[aria-label="Copy API key ID key-deleted"]')).not.toBeNull();
    expect(target.querySelector('button[aria-label="Copy provider ID prov-deleted"]')).not.toBeNull();
  });

  it('gates lookup queries and navigation links behind permissions for restricted users', async () => {
    const requestedPaths: string[] = [];
    serve((request) => {
      requestedPaths.push(new URL(request.url).pathname);
      return json({ items: [] });
    }, []);

    const { target } = mountDetail(makeJob());

    expect(requestedPaths).not.toContain('/api/v1/api-keys');
    expect(target.querySelector('a[href="/keys/key-1"]')).toBeNull();
    expect(target.querySelector('a[href="/providers/prov-1"]')).toBeNull();
    expect(target.textContent).toContain('key-1');
    expect(target.textContent).toContain('OpenAI Primary');
    expect(target.querySelector('button[aria-label="Copy API key ID key-1"]')).not.toBeNull();
    expect(target.querySelector('button[aria-label="Copy provider ID prov-1"]')).not.toBeNull();
  });
});
