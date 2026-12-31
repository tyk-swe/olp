import { flushSync } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import { providerKeys, type Provider, type ProviderModelInventory } from '#lib/domain/providers/api.js';
import { json, problem, serve } from '#lib/session/test/transport.js';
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

const secondProviderEntry = {
  provider_id: 'prov-2',
  provider_name: 'Anthropic',
  provider_kind: 'anthropic',
  model: {
    id: 'model-2',
    upstream_model: 'claude-3-7-sonnet',
    display_name: 'Claude 3.7 Sonnet',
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

  it('reuses cached provider details across multi-provider entries and deduplicates provider requests', async () => {
    const requestedPaths: string[] = [];
    serve(
      async (request) => {
        const path = new URL(request.url).pathname;
        requestedPaths.push(path);
        if (path === '/api/v1/providers/prov-2') {
          return json({ id: 'prov-2', name: 'Anthropic', kind: 'anthropic', project_id: 'proj-2' });
        }
        return json({ items: [] });
      },
      ['read', 'configure']
    );

    const duplicateFirstProviderEntry = {
      ...inventoryEntry,
      model: { ...inventoryEntry.model, id: 'model-1b', upstream_model: 'gpt-4o-mini', display_name: 'GPT-4o Mini' }
    } as unknown as ProviderModelInventory;

    const { target } = mountWithState(
      BulkPublishModelsDrawer,
      {
        entries: [inventoryEntry, duplicateFirstProviderEntry, secondProviderEntry],
        onClose: vi.fn(),
        onPublished: vi.fn()
      },
      {
        attach: true,
        configureClient: (client) => {
          client.setDefaultOptions({ queries: { retry: false, staleTime: 60_000 } });
          client.setQueryData(providerKeys.detail('prov-1'), {
            id: 'prov-1',
            name: 'OpenAI',
            kind: 'openai',
            project_id: 'proj-1'
          } as unknown as Provider);
        }
      }
    );

    await eventually(() => {
      expect(target.querySelector('input[aria-label="Route slug for gpt-4o"]')).not.toBeNull();
      expect(target.querySelector('input[aria-label="Route slug for claude-3-7-sonnet"]')).not.toBeNull();
    });

    expect(requestedPaths).toEqual(['/api/v1/providers/prov-2']);
  });

  it('handles an empty entry list cleanly without leaving a loading skeleton', () => {
    serve(() => json({ items: [] }), ['read', 'configure']);

    const { target } = mountWithState(
      BulkPublishModelsDrawer,
      { entries: [], onClose: vi.fn(), onPublished: vi.fn() },
      { attach: true }
    );

    expect(target.textContent).not.toContain('Loading provider settings…');
    expect(findButton(target, 'Publish 0 routes')?.disabled).toBe(true);
  });

  it('refetches only failed provider detail queries when clicking Reload', async () => {
    let failSecond = true;
    const calls: Record<string, number> = { 'prov-1': 0, 'prov-2': 0 };

    serve(
      (request) => {
        const path = new URL(request.url).pathname;
        if (path === '/api/v1/providers/prov-1') {
          calls['prov-1'] += 1;
          return json({ id: 'prov-1', name: 'OpenAI', kind: 'openai', project_id: null });
        }
        if (path === '/api/v1/providers/prov-2') {
          calls['prov-2'] += 1;
          if (failSecond) return problem(500, 'Provider 2 unavailable');
          return json({ id: 'prov-2', name: 'Anthropic', kind: 'anthropic', project_id: null });
        }
        return json({ items: [] });
      },
      ['read', 'configure']
    );

    const { target } = mountWithState(
      BulkPublishModelsDrawer,
      { entries: [inventoryEntry, secondProviderEntry], onClose: vi.fn(), onPublished: vi.fn() },
      { attach: true }
    );

    const reloadButton = await eventually(() => {
      expect(target.textContent).toContain('Provider 2 unavailable');
      const button = findButton(target, 'Reload');
      expect(button).not.toBeUndefined();
      return button!;
    });

    failSecond = false;
    reloadButton.click();
    flushSync();

    await eventually(() => {
      expect(target.querySelector('input[aria-label="Route slug for claude-3-7-sonnet"]')).not.toBeNull();
    });

    expect(calls['prov-1']).toBe(1);
    expect(calls['prov-2']).toBe(2);
  });

  it('aborts in-flight provider detail requests when unmounted while loading', async () => {
    const signals: AbortSignal[] = [];

    serve(
      (request) =>
        new Promise<Response>((_, reject) => {
          signals.push(request.signal);
          request.signal.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')), {
            once: true
          });
        }),
      ['read', 'configure']
    );

    const mounted = mountWithState(
      BulkPublishModelsDrawer,
      { entries: [inventoryEntry, secondProviderEntry], onClose: vi.fn(), onPublished: vi.fn() },
      { attach: true }
    );

    await eventually(() => expect(signals).toHaveLength(2));
    expect(signals.every((signal) => !signal.aborted)).toBe(true);

    await mounted.unmount();
    expect(signals.every((signal) => signal.aborted)).toBe(true);
  });
});
