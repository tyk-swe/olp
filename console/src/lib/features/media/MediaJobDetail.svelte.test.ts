import { describe, expect, it } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { mountWithState } from '#test/mount.js';
import type { MediaJob } from './api.js';
import MediaJobDetail from './MediaJobDetail.svelte';

function makeJob(overrides: Partial<MediaJob> = {}): MediaJob {
  return {
    id: 'job-123',
    upstream_job_id: 'up-456',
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

describe('MediaJobDetail', () => {
  it('resolves API key name and renders role-gated API key and provider links with copy controls while keeping job IDs monospace', async () => {
    serve(
      (request) => {
        const path = new URL(request.url).pathname;
        if (path === '/api/v1/api-keys') return json({ items: [{ id: 'key-1', name: 'Media Studio Key' }] });
        return json({ items: [] });
      },
      ['read']
    );

    const { target } = mountWithState(
      MediaJobDetail,
      {
        job: makeJob(),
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

    await eventually(() => {
      const keyLink = target.querySelector<HTMLAnchorElement>('a[href="/keys/key-1"]');
      expect(keyLink?.textContent?.trim()).toBe('Media Studio Key');
    });

    const providerLinks = [...target.querySelectorAll<HTMLAnchorElement>('a[href="/providers/prov-1"]')];
    expect(providerLinks.length).toBeGreaterThanOrEqual(1);
    expect(providerLinks.every((link) => link.textContent?.trim() === 'OpenAI Primary')).toBe(true);

    expect(target.querySelector('button[aria-label="Copy API key ID key-1"]')).not.toBeNull();
    expect(target.querySelector('button[aria-label="Copy provider ID prov-1"]')).not.toBeNull();

    const codes = [...target.querySelectorAll('code')].map((code) => code.textContent?.trim());
    expect(codes).toContain('job-123');
    expect(codes).toContain('up-456');
  });

  it('falls back to raw API key ID when the key is deleted', async () => {
    serve(
      (request) => {
        const path = new URL(request.url).pathname;
        if (path === '/api/v1/api-keys') return json({ items: [{ id: 'key-other', name: 'Other Key' }] });
        return json({ items: [] });
      },
      ['read']
    );

    const { target } = mountWithState(
      MediaJobDetail,
      {
        job: makeJob({ api_key_id: 'key-deleted' }),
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

    await eventually(() => {
      const keyLink = target.querySelector<HTMLAnchorElement>('a[href="/keys/key-deleted"]');
      expect(keyLink?.textContent?.trim()).toBe('key-deleted');
      expect(keyLink?.classList.contains('mono')).toBe(true);
    });
    expect(target.querySelector('button[aria-label="Copy API key ID key-deleted"]')).not.toBeNull();
  });

  it('skips API key lookup and renders plain text references with copy buttons when permissions are missing', async () => {
    const requestedPaths: string[] = [];
    serve((request) => {
      requestedPaths.push(new URL(request.url).pathname);
      return json({ items: [] });
    }, []);

    const { target } = mountWithState(
      MediaJobDetail,
      {
        job: makeJob(),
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

    expect(target.querySelector('a[href="/keys/key-1"]')).toBeNull();
    expect(target.querySelector('a[href="/providers/prov-1"]')).toBeNull();
    expect(target.textContent).toContain('key-1');
    expect(target.textContent).toContain('OpenAI Primary');
    expect(target.querySelector('button[aria-label="Copy API key ID key-1"]')).not.toBeNull();
    expect(target.querySelector('button[aria-label="Copy provider ID prov-1"]')).not.toBeNull();
    expect(requestedPaths).not.toContain('/api/v1/api-keys');
  });
});
