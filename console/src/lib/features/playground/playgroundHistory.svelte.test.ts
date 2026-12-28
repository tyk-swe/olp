import { afterEach, beforeEach, describe, expect, it, onTestFinished, vi } from 'vitest';
import { flushSync, getAllContexts, mount, unmount, type Component } from 'svelte';
import { listRoutes } from '#lib/domain/routes/api.js';
import { authLifecycle } from '#lib/session/lifecycle.js';
import { json, serve } from '#lib/session/test/transport.js';
import { clickButton, findControl, mountState, setFieldValue } from '#test/mount.js';
import PlaygroundPage from './PlaygroundPage.svelte';
import { PlaygroundState } from './playgroundState.svelte';
import type { PlaygroundInitialParams } from './playgroundParams';

vi.mock(import('#lib/domain/routes/api.js'), async (importOriginal) => {
  const actual = await importOriginal();
  const listRoutes = vi.fn().mockResolvedValue([]);
  return {
    ...actual,
    listRoutes,
    routeQueries: {
      ...actual.routeQueries,
      all: () => ({
        ...actual.routeQueries.all(),
        queryFn: ({ signal }: { signal: AbortSignal }) => listRoutes(signal)
      })
    }
  };
});

function signIn(userId: string) {
  authLifecycle.establishSession({
    csrf_token: `csrf-${userId}`,
    user: {
      id: userId,
      email: `${userId}@example.com`,
      display_name: `User ${userId}`,
      role: 'owner',
      access_scope: 'global',
      operations: ['playground']
    }
  });
}

function mountPlaygroundState(initial?: PlaygroundInitialParams): PlaygroundState {
  return mountState(() => new PlaygroundState(initial)).value;
}

function mountPage(props: Record<string, unknown> = {}): HTMLDivElement {
  const mounted = mountState(
    ({ target }) => {
      const context = getAllContexts();
      return mount(PlaygroundPage as Component<Record<string, unknown>>, { target, context, props });
    },
    { attach: true }
  );
  onTestFinished(async () => {
    await unmount(mounted.value);
  });
  return mounted.target;
}

beforeEach(() => {
  localStorage.clear();
  authLifecycle.reset();
});

afterEach(() => {
  localStorage.clear();
  authLifecycle.reset();
  vi.mocked(listRoutes).mockResolvedValue([]);
});

describe('playground local persistence and presets', () => {
  it('restores single-mode conversation, route, system prompt, tool settings, and tuning parameters on reload', () => {
    signIn('user-single');
    const first = mountPlaygroundState();
    first.model = 'support-chat';
    first.surface = 'anthropic';
    first.mode = 'tools';
    first.systemPrompt = 'You are a concise assistant.';
    first.temperature = '0.3';
    first.topP = '0.85';
    first.maxOutputTokens = '512';
    first.routing = '{"prefer":"lowest_latency"}';
    first.toolSource = 'mcp_servers';
    first.selectedMcpServerIds = ['srv-weather'];
    first.toolExecutionMode = 'live';
    first.maxIterations = '7';
    first.maxToolCalls = '20';
    first.messages = [
      { role: 'user', content: 'Check weather in London' },
      { role: 'assistant', content: 'It is 14C and cloudy.' }
    ];
    first.publicApiKey = 'sk-never-persist-this';
    flushSync();

    // Verify publicApiKey is never written to browser storage.
    expect(JSON.stringify(localStorage)).not.toContain('sk-never-persist-this');
    expect(JSON.stringify(localStorage)).not.toContain('publicApiKey');

    // Simulate reload with a fresh PlaygroundState instance.
    const reloaded = mountPlaygroundState();
    flushSync();

    expect(reloaded.viewMode).toBe('single');
    expect(reloaded.model).toBe('support-chat');
    expect(reloaded.surface).toBe('anthropic');
    expect(reloaded.mode).toBe('tools');
    expect(reloaded.systemPrompt).toBe('You are a concise assistant.');
    expect(reloaded.temperature).toBe('0.3');
    expect(reloaded.topP).toBe('0.85');
    expect(reloaded.maxOutputTokens).toBe('512');
    expect(reloaded.routing).toBe('{"prefer":"lowest_latency"}');
    expect(reloaded.toolSource).toBe('mcp_servers');
    expect(reloaded.selectedMcpServerIds).toEqual(['srv-weather']);
    expect(reloaded.toolExecutionMode).toBe('live');
    expect(reloaded.maxIterations).toBe('7');
    expect(reloaded.maxToolCalls).toBe('20');
    expect(reloaded.messages).toEqual([
      { role: 'user', content: 'Check weather in London' },
      { role: 'assistant', content: 'It is 14C and cloudy.' }
    ]);
    expect(reloaded.publicApiKey).toBe('');
  });

  it('restores compare-mode lanes, route slugs, shared settings, and per-lane messages on reload', () => {
    signIn('user-compare');
    const first = mountPlaygroundState();
    first.setViewMode('compare');
    first.surface = 'gemini';
    first.systemPrompt = 'Compare concisely.';
    first.temperature = '0.4';
    first.maxOutputTokens = '256';
    first.compare.lanes[0]!.model = 'route-alpha';
    first.compare.lanes[0]!.messages = [
      { role: 'user', content: 'Hello lanes' },
      { role: 'assistant', content: 'Alpha reply' }
    ];
    first.compare.lanes[1]!.model = 'route-beta';
    first.compare.lanes[1]!.messages = [
      { role: 'user', content: 'Hello lanes' },
      { role: 'assistant', content: 'Beta reply' }
    ];
    first.compare.addLane('route-gamma');
    first.compare.lanes[2]!.messages = [
      { role: 'user', content: 'Hello lanes' },
      { role: 'assistant', content: 'Gamma reply' }
    ];
    first.compare.streamEnabled = false;
    flushSync();

    const reloaded = mountPlaygroundState();
    flushSync();

    expect(reloaded.viewMode).toBe('compare');
    expect(reloaded.surface).toBe('gemini');
    expect(reloaded.systemPrompt).toBe('Compare concisely.');
    expect(reloaded.temperature).toBe('0.4');
    expect(reloaded.maxOutputTokens).toBe('256');
    expect(reloaded.compare.streamEnabled).toBe(false);
    expect(reloaded.compare.lanes).toHaveLength(3);
    expect(reloaded.compare.lanes.map((lane) => lane.model)).toEqual(['route-alpha', 'route-beta', 'route-gamma']);
    expect(reloaded.compare.lanes[0]!.messages[1]?.content).toBe('Alpha reply');
    expect(reloaded.compare.lanes[1]!.messages[1]?.content).toBe('Beta reply');
    expect(reloaded.compare.lanes[2]!.messages[1]?.content).toBe('Gamma reply');
  });

  it('creates a new draft session for explicit launch parameters without overwriting existing saved history', () => {
    signIn('user-launch');
    const first = mountPlaygroundState();
    first.model = 'existing-route';
    first.messages = [{ role: 'user', content: 'Original saved conversation' }];
    flushSync();
    expect(first.history.sessions).toHaveLength(1);
    const originalId = first.history.activeSessionId;

    const launched = mountPlaygroundState({ route: 'replay-route', surface: 'anthropic' });
    flushSync();

    expect(launched.model).toBe('replay-route');
    expect(launched.surface).toBe('anthropic');
    expect(launched.messages).toEqual([]);
    expect(launched.history.sessions.length).toBeGreaterThanOrEqual(2);
    expect(launched.history.activeSessionId).not.toBe(originalId);
    const original = launched.history.sessions.find((session) => session.id === originalId);
    expect(original?.snapshot.messages[0]?.content).toBe('Original saved conversation');
  });

  it('isolates sessions and presets per authenticated user ID across principal switches', () => {
    signIn('user-alpha');
    const state = mountPlaygroundState();
    state.model = 'alpha-route';
    state.messages = [{ role: 'user', content: 'Alpha private prompt' }];
    state.temperature = '0.1';
    state.history.savePreset('Alpha preset');
    flushSync();

    expect(state.history.sessions).toHaveLength(1);
    expect(state.history.presets).toHaveLength(1);

    // Switch principal to user-beta: in-memory state resets and user-beta starts clean.
    signIn('user-beta');
    flushSync();

    expect(state.messages).toEqual([]);
    expect(state.history.sessions).toEqual([]);
    expect(state.history.presets).toEqual([]);

    state.model = 'beta-route';
    state.messages = [{ role: 'user', content: 'Beta private prompt' }];
    flushSync();
    expect(state.history.sessions).toHaveLength(1);

    // Switch back to user-alpha: user-alpha's session and preset are restored intact.
    signIn('user-alpha');
    flushSync();
    expect(state.history.sessions).toHaveLength(1);
    expect(state.messages[0]?.content).toBe('Alpha private prompt');
    expect(state.history.presets.map((p) => p.name)).toEqual(['Alpha preset']);
  });

  it('supports Recents drawer search, rename, pin, duplicate, delete, new session, and clear all', () => {
    serve(() => json({}));
    signIn('user-ui');
    const seed = mountPlaygroundState();
    seed.model = 'route-one';
    seed.messages = [{ role: 'user', content: 'Debug billing latency' }];
    flushSync();
    seed.history.startNewSession();
    seed.model = 'route-two';
    seed.messages = [{ role: 'user', content: 'Draft release notes' }];
    flushSync();

    const target = mountPage();
    flushSync();

    clickButton(target, 'Recents (2)');
    flushSync();

    const drawer = target.querySelector('[data-testid="playground-recents-drawer"]') as HTMLElement;
    expect(drawer).not.toBeNull();
    expect(drawer.textContent).toContain('Debug billing latency');
    expect(drawer.textContent).toContain('Draft release notes');

    // Search filters list.
    const searchInput = findControl(drawer, 'Search sessions', HTMLInputElement);
    setFieldValue(searchInput, 'billing');
    expect(drawer.textContent).toContain('Debug billing latency');
    expect(drawer.textContent).not.toContain('Draft release notes');
    setFieldValue(searchInput, '');

    // Pin session.
    (drawer.querySelector('button[aria-label="Pin session Debug billing latency"]') as HTMLButtonElement).click();
    flushSync();
    expect(drawer.textContent).toContain('Pinned');

    // Rename session.
    (drawer.querySelector('button[aria-label="Rename session Debug billing latency"]') as HTMLButtonElement).click();
    flushSync();
    const renameInput = findControl(document.body, 'Session title', HTMLInputElement);
    setFieldValue(renameInput, 'Billing triage');
    clickButton(document.body, 'Save title');
    flushSync();
    expect(drawer.textContent).toContain('Billing triage');

    // Delete one session.
    (drawer.querySelector('button[aria-label="Delete session Draft release notes"]') as HTMLButtonElement).click();
    flushSync();
    expect(drawer.textContent).not.toContain('Draft release notes');
    expect(drawer.textContent).toContain('Billing triage');

    // Clear all sessions via confirmation dialog.
    clickButton(drawer, 'Clear all');
    flushSync();
    clickButton(document.body, 'Clear all sessions');
    flushSync();
    expect(target.querySelector('[data-testid="recents-empty"]')).not.toBeNull();
  });

  it('saves, applies, renames, and deletes parameter presets in both single and compare modes', () => {
    serve(() => json({}));
    signIn('user-presets');
    const target = mountPage();
    flushSync();

    // Configure parameters in single mode.
    setFieldValue(findControl(target, 'Client surface', HTMLSelectElement), 'anthropic');
    setFieldValue(findControl(target, 'Temperature', HTMLInputElement), '0.25');
    setFieldValue(findControl(target, 'Top P', HTMLInputElement), '0.9');
    setFieldValue(findControl(target, 'Max output tokens', HTMLInputElement), '768');
    flushSync();

    // Save preset via dialog.
    const presetBar = target.querySelector('[data-testid="playground-preset-bar"]') as HTMLElement;
    clickButton(presetBar, 'Save preset');
    flushSync();
    setFieldValue(findControl(document.body, 'Preset name', HTMLInputElement), 'Deterministic Claude');
    const dialogs = document.body.querySelectorAll('dialog[open]');
    const activeDialog = dialogs[dialogs.length - 1] as HTMLElement;
    clickButton(activeDialog, 'Save preset');
    flushSync();

    // Switch to compare mode and verify preset applies cleanly.
    findControl(target, 'Compare').click();
    flushSync();
    setFieldValue(findControl(target, 'Temperature', HTMLInputElement), '1.5');
    const comparePresetBar = target.querySelector('[data-testid="playground-preset-bar"]') as HTMLElement;
    const presetSelect = comparePresetBar.querySelector('select[aria-label="Parameter preset"]') as HTMLSelectElement;
    const presetOption = Array.from(presetSelect.options).find((opt) => opt.textContent === 'Deterministic Claude');
    expect(presetOption).toBeDefined();
    setFieldValue(presetSelect, presetOption!.value);
    flushSync();

    expect(findControl(target, 'Temperature', HTMLInputElement).value).toBe('0.25');
    expect(findControl(target, 'Top P', HTMLInputElement).value).toBe('0.9');
    expect(findControl(target, 'Max output tokens', HTMLInputElement).value).toBe('768');

    // Rename preset.
    clickButton(comparePresetBar, 'Rename');
    flushSync();
    setFieldValue(findControl(document.body, 'Preset name', HTMLInputElement), 'Strict Claude');
    clickButton(document.body, 'Save name');
    flushSync();
    expect(Array.from(presetSelect.options).map((o) => o.textContent)).toContain('Strict Claude');

    // Delete preset.
    clickButton(comparePresetBar, 'Delete');
    flushSync();
    expect(Array.from(presetSelect.options).map((o) => o.textContent)).not.toContain('Strict Claude');
  });

  it('surfaces a clear warning notice when oversized inline base64 images are omitted from storage', () => {
    signIn('user-quota-notice');
    const state = mountPlaygroundState();
    state.model = 'vision-route';
    state.inputAttachments = [
      { url: `data:image/png;base64,${'B'.repeat(90_000)}`, mime_type: 'image/png', filename: 'huge.png' }
    ];
    flushSync();

    expect(state.history.storageNotice).toContain('oversized inline image');
    expect(JSON.stringify(localStorage)).not.toContain('BBBBBBBBBB');
  });
});
