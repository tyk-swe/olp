import { notifyManager } from '@tanstack/svelte-query';
import { flushSync, getAllContexts, mount, unmount } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import { providerKeys, type ProviderModelInventory } from '#lib/domain/providers/api.js';
import { json, problem, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, mountState, mountWithState } from '#test/mount.js';
import CapabilityEditor from './CapabilityEditor.svelte';

const inventoryEntry = {
  provider_id: 'prov-1',
  provider_name: 'OpenAI',
  provider_kind: 'openai',
  model: {
    id: 'model-1',
    upstream_model: 'gpt-4o',
    display_name: 'GPT-4o',
    enabled: true,
    capabilities: [{ operation: 'generation', surface: 'openai_chat_completions', mode: 'sync' }]
  }
} as unknown as ProviderModelInventory;

const providerDetail = {
  id: 'prov-1',
  name: 'OpenAI',
  kind: 'openai',
  state: 'draft',
  pending_activation: false,
  etag: '"etag-1"',
  configuration: {}
};

const modelRecord = {
  id: 'model-1',
  upstream_model: 'gpt-4o',
  display_name: 'GPT-4o',
  enabled: true,
  capabilities: [{ operation: 'generation', surface: 'openai_chat_completions', mode: 'sync' }]
};

const capabilityChoices = [
  { operation: 'generation', surface: 'openai_chat_completions', mode: 'sync' },
  { operation: 'generation', surface: 'openai_chat_completions', mode: 'stream' }
];

function serveCapabilities(options?: { models?: (typeof modelRecord)[]; onPatch?: (body: unknown) => void }) {
  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (request.method === 'GET' && path === '/api/v1/providers/prov-1/models') {
        return json({ provider: providerDetail, items: options?.models ?? [modelRecord], next_cursor: null });
      }
      if (request.method === 'GET' && path === '/api/v1/provider-kinds/openai/capabilities') {
        return json({ capabilities: capabilityChoices });
      }
      if (request.method === 'PATCH' && path === '/api/v1/providers/prov-1/models/model-1') {
        const body = await request.json();
        options?.onPatch?.(body);
        return json({ ...providerDetail, etag: '"etag-2"' });
      }
      return json({ items: [] });
    },
    ['read', 'configure']
  );
}

describe('CapabilityEditor', () => {
  it('loads via createQuery, preserves unsaved edits across background refetches, tracks dirty state, and invalidates snapshot on save', async () => {
    const patched = vi.fn();
    serveCapabilities({ onPatch: patched });
    const onClose = vi.fn();
    const onSaved = vi.fn();

    const { target, client } = mountWithState(
      CapabilityEditor,
      { entry: inventoryEntry, onClose, onSaved },
      { attach: true }
    );

    const checkboxes = await eventually(() => {
      const inputs = [...target.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')];
      expect(inputs).toHaveLength(2);
      return inputs;
    });

    expect(checkboxes[0]!.checked).toBe(true);
    expect(checkboxes[1]!.checked).toBe(false);
    expect(target.textContent).toContain('1 of 64 capabilities selected');

    // Toggle second capability -> dirty
    checkboxes[1]!.checked = true;
    checkboxes[1]!.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();
    expect(target.textContent).toContain('2 of 64 capabilities selected');

    // Background refetch must not overwrite unsaved checkbox edits
    await client.refetchQueries({ queryKey: providerKeys.snapshot('prov-1') });
    flushSync();
    expect(checkboxes[1]!.checked).toBe(true);
    expect(target.textContent).toContain('2 of 64 capabilities selected');

    // Escape opens discard confirmation when dirty
    const dialog = target.querySelector('dialog')!;
    const escapeEvent = new Event('cancel', { cancelable: true });
    dialog.dispatchEvent(escapeEvent);
    flushSync();
    expect(escapeEvent.defaultPrevented).toBe(true);
    expect(target.textContent).toContain('Discard unsaved changes?');
    findButton(target.querySelectorAll('dialog')[1]!, 'Cancel')!.click();
    flushSync();

    // Save capabilities and verify snapshot query is invalidated
    const invalidateSpy = vi.spyOn(client, 'invalidateQueries');
    findButton(target, 'Save capabilities')!.click();
    await eventually(() => expect(patched).toHaveBeenCalledOnce());
    await eventually(() => expect(onSaved).toHaveBeenCalledOnce());
    expect(onClose).toHaveBeenCalledOnce();
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: providerKeys.snapshot('prov-1') });
  });

  it('shows the missing-model error when the model ID is absent from the snapshot', async () => {
    serveCapabilities({ models: [] });

    const { target } = mountWithState(CapabilityEditor, { entry: inventoryEntry, onClose: vi.fn() }, { attach: true });

    await eventually(() => {
      expect(target.textContent).toContain('This model is no longer available.');
    });
    expect(findButton(target, 'Save capabilities')?.disabled).toBe(true);
    expect(findButton(target, 'Reload')).not.toBeUndefined();
  });

  it('shows load errors and reloads both queries and selections when clicking Reload', async () => {
    let fail = true;
    let snapshotCalls = 0;
    let optionsCalls = 0;

    serve(
      (request) => {
        const path = new URL(request.url).pathname;
        if (path === '/api/v1/providers/prov-1/models') {
          snapshotCalls += 1;
          if (fail) return problem(500, 'Snapshot failed');
          return json({ provider: providerDetail, items: [modelRecord], next_cursor: null });
        }
        if (path === '/api/v1/provider-kinds/openai/capabilities') {
          optionsCalls += 1;
          if (fail) return problem(500, 'Options failed');
          return json({ capabilities: capabilityChoices });
        }
        return json({ items: [] });
      },
      ['read', 'configure']
    );

    const { target } = mountWithState(CapabilityEditor, { entry: inventoryEntry, onClose: vi.fn() }, { attach: true });

    const reloadButton = await eventually(() => {
      expect(target.textContent).toContain('Snapshot failed');
      const button = findButton(target, 'Reload');
      expect(button).not.toBeUndefined();
      return button!;
    });

    fail = false;
    reloadButton.click();
    flushSync();

    await eventually(() => {
      const inputs = target.querySelectorAll<HTMLInputElement>('input[type="checkbox"]');
      expect(inputs).toHaveLength(2);
      expect(inputs[0]!.checked).toBe(true);
      expect(inputs[1]!.checked).toBe(false);
    });
    expect(snapshotCalls).toBe(2);
    expect(optionsCalls).toBe(2);
  });

  it('aborts in-flight read requests when unmounted while loading', async () => {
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

    const mounted = mountWithState(CapabilityEditor, { entry: inventoryEntry, onClose: vi.fn() }, { attach: true });

    await eventually(() => expect(signals).toHaveLength(2));
    expect(signals.every((signal) => !signal.aborted)).toBe(true);

    await mounted.unmount();
    expect(signals.every((signal) => signal.aborted)).toBe(true);
  });

  it('shows updated capabilities when reopened after saving with a shared QueryClient', async () => {
    let serverCapabilities = [...capabilityChoices];
    let etag = '"etag-1"';

    serve(
      async (request) => {
        const path = new URL(request.url).pathname;
        if (request.method === 'GET' && path === '/api/v1/providers/prov-1/models') {
          return json({
            provider: { ...providerDetail, etag },
            items: [{ ...modelRecord, capabilities: serverCapabilities }],
            next_cursor: null
          });
        }
        if (request.method === 'GET' && path === '/api/v1/provider-kinds/openai/capabilities') {
          return json({ capabilities: capabilityChoices });
        }
        if (request.method === 'PATCH' && path === '/api/v1/providers/prov-1/models/model-1') {
          const body = (await request.json()) as { capabilities: typeof capabilityChoices };
          serverCapabilities = body.capabilities;
          etag = '"etag-2"';
          return json({ ...providerDetail, etag });
        }
        return json({ items: [] });
      },
      ['read', 'configure']
    );

    const host = mountState(() => getAllContexts(), { attach: true });
    let closed = false;
    let first: ReturnType<typeof mount> | undefined;
    first = mount(CapabilityEditor, {
      target: host.target,
      props: {
        entry: inventoryEntry,
        onClose: () => {
          closed = true;
          const instance = first;
          first = undefined;
          if (instance) void unmount(instance);
        }
      },
      context: host.value
    });
    flushSync();

    const firstInputs = await eventually(() => {
      const inputs = [...host.target.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')];
      expect(inputs).toHaveLength(2);
      expect(inputs.filter((input) => input.checked)).toHaveLength(2);
      return inputs;
    });

    // Uncheck streaming capability and save
    firstInputs[1]!.checked = false;
    firstInputs[1]!.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();

    findButton(host.target, 'Save capabilities')!.click();
    await eventually(() => expect(closed).toBe(true));
    flushSync();

    // Immediately reopen CapabilityEditor sharing the same QueryClient
    const second = mount(CapabilityEditor, {
      target: host.target,
      props: { entry: inventoryEntry, onClose: vi.fn() },
      context: host.value
    });
    flushSync();

    try {
      await eventually(() => {
        const inputs = [...host.target.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')];
        expect(inputs).toHaveLength(2);
        expect(inputs.filter((input) => input.checked)).toHaveLength(1);
      });
    } finally {
      await unmount(second);
    }
  });

  it('saves unsaved edits against the ETag they were based on, not a newer background snapshot', async () => {
    const fresh = Promise.withResolvers<void>();
    const ifMatch = vi.fn();

    serve(
      async (request) => {
        const path = new URL(request.url).pathname;
        if (request.method === 'GET' && path === '/api/v1/providers/prov-1/models') {
          await fresh.promise;
          return json({
            provider: { ...providerDetail, etag: '"etag-2"' },
            items: [{ ...modelRecord, capabilities: [capabilityChoices[1]!] }],
            next_cursor: null
          });
        }
        if (request.method === 'PATCH') {
          ifMatch(request.headers.get('If-Match'));
          return problem(412, 'Changed elsewhere');
        }
        return json({ items: [] });
      },
      ['read', 'configure']
    );

    const { target, client } = mountWithState(
      CapabilityEditor,
      { entry: inventoryEntry, onClose: vi.fn() },
      {
        attach: true,
        configureClient: (client) => {
          client.setQueryData(providerKeys.snapshot('prov-1'), {
            provider: providerDetail,
            items: [{ ...modelRecord, capabilities: capabilityChoices }]
          });
          client.setQueryData(providerKeys.kindCapabilities('openai'), capabilityChoices);
        }
      }
    );

    const inputs = await eventually(() => {
      const found = [...target.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')];
      expect(found.filter((input) => input.checked)).toHaveLength(2);
      return found;
    });
    inputs[1]!.checked = false;
    inputs[1]!.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();

    fresh.resolve();
    await eventually(() => expect(client.isFetching()).toBe(0));
    // Observers are notified in scheduled batches; queue behind the one carrying the fresh snapshot.
    const notified = Promise.withResolvers<void>();
    notifyManager.schedule(() => notified.resolve());
    await notified.promise;
    flushSync();

    findButton(target, 'Save capabilities')!.click();
    await eventually(() => expect(ifMatch).toHaveBeenCalledWith('"etag-1"'));
  });

  it('resyncs clean selections when a background refetch replaces stale cached snapshot data', async () => {
    let resolveFresh!: () => void;
    const freshGate = new Promise<void>((resolve) => {
      resolveFresh = resolve;
    });

    serve(
      async (request) => {
        const path = new URL(request.url).pathname;
        if (request.method === 'GET' && path === '/api/v1/providers/prov-1/models') {
          await freshGate;
          return json({
            provider: { ...providerDetail, etag: '"etag-2"' },
            items: [{ ...modelRecord, capabilities: [capabilityChoices[0]!] }],
            next_cursor: null
          });
        }
        if (request.method === 'GET' && path === '/api/v1/provider-kinds/openai/capabilities') {
          return json({ capabilities: capabilityChoices });
        }
        return json({ items: [] });
      },
      ['read', 'configure']
    );

    const { target } = mountWithState(
      CapabilityEditor,
      { entry: inventoryEntry, onClose: vi.fn() },
      {
        attach: true,
        configureClient: (client) => {
          client.setQueryData(providerKeys.snapshot('prov-1'), {
            provider: providerDetail,
            items: [{ ...modelRecord, capabilities: capabilityChoices }]
          });
          client.setQueryData(providerKeys.kindCapabilities('openai'), capabilityChoices);
        }
      }
    );

    await eventually(() => {
      const inputs = [...target.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')];
      expect(inputs).toHaveLength(2);
      expect(inputs.filter((input) => input.checked)).toHaveLength(2);
    });

    resolveFresh();

    await eventually(() => {
      const inputs = [...target.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')];
      expect(inputs).toHaveLength(2);
      expect(inputs.filter((input) => input.checked)).toHaveLength(1);
    });
  });
});
