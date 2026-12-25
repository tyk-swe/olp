import { flushSync } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import type { ProviderModelInventory } from '#lib/domain/providers/api.js';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import BulkPublishModelsDrawer from './BulkPublishModelsDrawer.svelte';

const inventoryEntry = {
  provider_id: 'prov-1',
  provider_name: 'OpenAI',
  provider_kind: 'openai',
  model: {
    id: 'model-1',
    upstream_model: 'gpt-4o',
    display_name: 'GPT-4o',
    capabilities: [{ operation: 'generation' }]
  }
} as unknown as ProviderModelInventory;

function serveBulkPublish(onPublish?: (body: unknown) => void) {
  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/providers/prov-1') {
        return json({ id: 'prov-1', name: 'OpenAI', kind: 'openai', project_id: null });
      }
      if (request.method === 'POST' && path === '/api/v1/routes/batch') {
        const body = await request.json();
        onPublish?.(body);
        return json({ created: [{ slug: 'custom-slug' }], skipped: [] }, 201);
      }
      return json({ items: [] });
    },
    ['read', 'configure']
  );
}

describe('BulkPublishModelsDrawer', () => {
  it('blocks backdrop dismissal and prompts on Escape and Cancel when slugs, format, or conflict policy change', async () => {
    serveBulkPublish();
    const onClose = vi.fn();
    const onPublished = vi.fn();

    const { target } = mountWithState(
      BulkPublishModelsDrawer,
      { entries: [inventoryEntry], onClose, onPublished },
      { attach: true }
    );

    const slugInput = await eventually(() => {
      const input = target.querySelector<HTMLInputElement>('input[aria-label="Route slug for gpt-4o"]');
      expect(input).not.toBeNull();
      return input!;
    });
    const drawer = target.querySelector('dialog')!;

    // Backdrop click does not dismiss or prompt even when clean
    drawer.click();
    flushSync();
    expect(drawer.open).toBe(true);
    expect(target.querySelectorAll('dialog')).toHaveLength(1);
    expect(onClose).not.toHaveBeenCalled();

    // Edit custom route slug -> dirty
    setFieldValue(slugInput, 'team-gpt-4o');
    flushSync();

    // Backdrop click still does not dismiss or open discard prompt
    drawer.click();
    flushSync();
    expect(drawer.open).toBe(true);
    expect(target.querySelectorAll('dialog')).toHaveLength(1);
    expect(onClose).not.toHaveBeenCalled();

    // Clicking Cancel opens discard confirmation; keeping keeps the drawer open
    findButton(target, 'Cancel')!.click();
    flushSync();
    expect(target.querySelectorAll('dialog')).toHaveLength(2);
    expect(target.textContent).toContain('Discard unsaved changes?');
    findButton(target.querySelectorAll('dialog')[1]!, 'Cancel')!.click();
    flushSync();
    expect(target.querySelectorAll('dialog')).toHaveLength(1);
    expect(onClose).not.toHaveBeenCalled();

    // Reset slug back to default, then change slug format -> dirty again
    setFieldValue(slugInput, 'openai/gpt-4o');
    flushSync();
    const modelIdRadio = target.querySelector<HTMLInputElement>('input[type="radio"][value="model_id"]')!;
    modelIdRadio.checked = true;
    modelIdRadio.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();

    // Escape opens discard confirmation
    const escapeEvent = new Event('cancel', { cancelable: true });
    drawer.dispatchEvent(escapeEvent);
    flushSync();
    expect(escapeEvent.defaultPrevented).toBe(true);
    expect(target.querySelectorAll('dialog')).toHaveLength(2);
    findButton(target.querySelectorAll('dialog')[1]!, 'Cancel')!.click();
    flushSync();

    // Reset format back to default, then change conflict policy -> dirty again
    const prefixRadio = target.querySelector<HTMLInputElement>('input[type="radio"][value="provider_prefix"]')!;
    prefixRadio.checked = true;
    prefixRadio.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();

    const conflictSelect = findControl(target, 'If slug exists', HTMLSelectElement);
    setFieldValue(conflictSelect, 'fail', 'change');
    flushSync();

    // Confirming discard on Cancel closes the drawer
    findButton(target, 'Cancel')!.click();
    flushSync();
    expect(target.querySelectorAll('dialog')).toHaveLength(2);
    findButton(target, 'Discard changes')!.click();
    flushSync();
    expect(drawer.open).toBe(false);
    expect(onClose).toHaveBeenCalledOnce();
  });

  it('closes cleanly after a successful publish without opening a discard confirmation prompt', async () => {
    const published = vi.fn();
    serveBulkPublish(published);
    const onClose = vi.fn();
    const onPublished = vi.fn();

    const { target } = mountWithState(
      BulkPublishModelsDrawer,
      { entries: [inventoryEntry], onClose, onPublished },
      { attach: true }
    );

    const slugInput = await eventually(() => {
      const input = target.querySelector<HTMLInputElement>('input[aria-label="Route slug for gpt-4o"]');
      expect(input).not.toBeNull();
      return input!;
    });

    setFieldValue(slugInput, 'custom-slug');
    flushSync();

    findButton(target, 'Publish 1 route')!.click();
    await eventually(() => expect(published).toHaveBeenCalledOnce());
    await eventually(() => expect(onPublished).toHaveBeenCalledOnce());
    expect(onClose).toHaveBeenCalledOnce();
    expect(target.textContent).not.toContain('Discard unsaved changes?');
  });
});
