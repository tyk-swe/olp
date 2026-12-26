import { flushSync } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState } from '#test/mount.js';
import PricingSourceSnapshots from './PricingSourceSnapshots.svelte';
import type { PricingSource, PricingSourceSnapshotSummary } from './pricingSources.js';

const source: PricingSource = {
  id: 'source-1',
  name: 'Example price list',
  format: 'prices',
  url: 'https://prices.example.test/list.json',
  enabled: true,
  etag: 'etag-1',
  created_by: 'user-1',
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
  sync_interval_seconds: null,
  auto_publish: false,
  last_sync_at: null,
  last_sync_status: null,
  last_sync_error: null,
  next_sync_at: null
};

const snapshot: PricingSourceSnapshotSummary = {
  id: 'snapshot-1',
  source_id: source.id,
  catalog: null,
  sha256: 'a'.repeat(64),
  price_count: 1,
  currency: 'USD',
  fetched_at: '2026-01-01T00:00:00Z'
};

describe('PricingSourceSnapshots focus handoff', () => {
  it('moves focus across publish open/cancel, override removal, and Add override fallback', async () => {
    serve(
      (request) => {
        if (request.url.includes('/snapshots?')) return json({ items: [snapshot], next_cursor: null });
        return json({ items: [], next_cursor: null });
      },
      ['usage', 'settings']
    );

    const props = $state({
      source,
      open: true,
      fetched: undefined,
      latestRevision: undefined,
      canEdit: true,
      busy: '',
      publishId: '',
      publishEffectiveAt: '',
      publishOverrides: JSON.stringify([
        { provider_kind: 'openai', model: 'gpt-4o', operation: 'generation', currency: 'USD', input_per_million: '2' },
        {
          provider_kind: 'openai',
          model: 'gpt-4o-mini',
          operation: 'generation',
          currency: 'USD',
          input_per_million: '1'
        }
      ]),
      errors: {},
      onToggle: vi.fn(),
      onStartPublish(snap: PricingSourceSnapshotSummary) {
        props.publishId = snap.id;
      },
      onSubmitPublish() {
        props.publishId = '';
      },
      onCancelPublish() {
        props.publishId = '';
      }
    });

    const { target } = mountWithState(PricingSourceSnapshots, props, { attach: true });

    const publishTrigger = await eventually(() => {
      const btn = target.querySelector<HTMLButtonElement>('[data-publish-trigger]');
      expect(btn).toBeTruthy();
      return btn!;
    });

    // 1. Opening publish form focuses Effective at input
    publishTrigger.focus();
    publishTrigger.click();
    flushSync();
    await Promise.resolve();

    expect(document.activeElement).toBe(findControl(target, 'Effective at'));

    // 2. Removing an override focuses the next remaining Remove button, then falls back to Add override
    const removeButtons = () => target.querySelectorAll<HTMLButtonElement>('[data-remove-override]');
    expect(removeButtons()).toHaveLength(2);

    removeButtons()[0]!.focus();
    removeButtons()[0]!.click();
    flushSync();
    await Promise.resolve();

    expect(removeButtons()).toHaveLength(1);
    expect(document.activeElement).toBe(removeButtons()[0]);

    removeButtons()[0]!.focus();
    removeButtons()[0]!.click();
    flushSync();
    await Promise.resolve();

    expect(removeButtons()).toHaveLength(0);
    expect(document.activeElement).toBe(target.querySelector<HTMLButtonElement>('[data-add-override]'));

    // 3. Cancelling publish form restores focus to Publish… button
    const cancelBtn = findButton(target, 'Cancel')!;
    cancelBtn.focus();
    cancelBtn.click();
    flushSync();
    await Promise.resolve();

    expect(document.activeElement).toBe(target.querySelector<HTMLButtonElement>('[data-publish-trigger]'));

    // 4. Completing publication restores focus to Publish… button
    target.querySelector<HTMLButtonElement>('[data-publish-trigger]')!.focus();
    target.querySelector<HTMLButtonElement>('[data-publish-trigger]')!.click();
    flushSync();
    await Promise.resolve();

    const submitBtn = findButton(target, 'Publish')!;
    submitBtn.focus();
    submitBtn.click();
    flushSync();
    await Promise.resolve();
    await Promise.resolve();

    expect(document.activeElement).toBe(target.querySelector<HTMLButtonElement>('[data-publish-trigger]'));
  });

  it('omits aria-controls when collapsed and points to the mounted snapshots body when open', () => {
    serve(
      (request) => {
        if (request.url.includes('/snapshots?')) return json({ items: [snapshot], next_cursor: null });
        return json({ items: [], next_cursor: null });
      },
      ['usage', 'settings']
    );

    const props = $state({
      source,
      open: false,
      fetched: undefined,
      latestRevision: undefined,
      canEdit: true,
      busy: '',
      publishId: '',
      publishEffectiveAt: '',
      publishOverrides: '',
      errors: {},
      onToggle: vi.fn(),
      onStartPublish: vi.fn(),
      onSubmitPublish: vi.fn(),
      onCancelPublish: vi.fn()
    });

    const { target } = mountWithState(PricingSourceSnapshots, props);
    const toggle = target.querySelector<HTMLButtonElement>('.snapshots-toggle');
    expect(toggle).not.toBeNull();
    expect(toggle!.getAttribute('aria-expanded')).toBe('false');
    expect(toggle!.getAttribute('aria-controls')).toBeNull();
    expect(target.querySelector('.snapshots-body')).toBeNull();

    props.open = true;
    flushSync();

    const body = target.querySelector<HTMLDivElement>('.snapshots-body');
    expect(body).not.toBeNull();
    expect(body!.id).toBeTruthy();
    expect(toggle!.getAttribute('aria-expanded')).toBe('true');
    expect(toggle!.getAttribute('aria-controls')).toBe(body!.id);

    props.open = false;
    flushSync();

    expect(toggle!.getAttribute('aria-expanded')).toBe('false');
    expect(toggle!.getAttribute('aria-controls')).toBeNull();
    expect(target.querySelector('.snapshots-body')).toBeNull();
  });
});
