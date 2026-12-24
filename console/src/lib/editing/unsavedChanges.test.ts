import { afterEach, expect, it, vi } from 'vitest';
import type { beforeNavigate } from '$app/navigation';

type BeforeNavigate = Parameters<Parameters<typeof beforeNavigate>[0]>[0];

const guards = vi.hoisted(() => [] as ((navigation: BeforeNavigate) => void)[]);
const gotoMock = vi.hoisted(() => vi.fn<(url: string | URL) => Promise<void>>(() => Promise.resolve()));
vi.mock('$app/navigation', () => ({
  beforeNavigate: (guard: (navigation: BeforeNavigate) => void) => guards.push(guard),
  goto: gotoMock
}));

const { confirmDiscardChanges, guardUnsavedChanges } = await import('./unsavedChanges.js');
const { unsavedChangesPrompt } = await import('./unsavedChangesPrompt.svelte.js');

afterEach(() => {
  unsavedChangesPrompt.current?.finish(false);
  guards.length = 0;
  gotoMock.mockReset();
  gotoMock.mockResolvedValue(undefined);
  vi.unstubAllGlobals();
});

function navigate(from: string, to: string | null, type: BeforeNavigate['type'] = 'link') {
  const cancel = vi.fn();
  const navigation = {
    type,
    shallow: false,
    from: { url: new URL(from, 'http://console.test') },
    to: to ? { url: new URL(to, 'http://console.test') } : null,
    cancel
  } as unknown as BeforeNavigate;
  guards.forEach((guard) => guard(navigation));
  return cancel;
}

it('keeps a dirty draft when switching views of the same page', () => {
  guardUnsavedChanges(() => true);

  const cancel = navigate('/providers/p1', '/providers/p1?view=models');

  expect(unsavedChangesPrompt.current).toBeNull();
  expect(cancel).not.toHaveBeenCalled();
});

it('cancels leave navigations directly without calling window.confirm', () => {
  const confirm = vi.fn(() => false);
  vi.stubGlobal('confirm', confirm);
  guardUnsavedChanges(() => true);

  const cancel = navigate('/settings', null, 'leave');

  expect(cancel).toHaveBeenCalledOnce();
  expect(confirm).not.toHaveBeenCalled();
  expect(unsavedChangesPrompt.current).toBeNull();
});

it('opens the shared prompt on dirty in-app navigation and stays on page when cancelled', async () => {
  const confirm = vi.fn(() => false);
  vi.stubGlobal('confirm', confirm);
  guardUnsavedChanges(() => true);

  const cancel = navigate('/settings', '/providers');

  expect(cancel).toHaveBeenCalledOnce();
  expect(confirm).not.toHaveBeenCalled();
  expect(unsavedChangesPrompt.current?.title).toBe('Discard unsaved changes?');

  unsavedChangesPrompt.current!.finish(false);
  await Promise.resolve();

  expect(unsavedChangesPrompt.current).toBeNull();
  expect(gotoMock).not.toHaveBeenCalled();
});

it('replays confirmed in-app navigation once without looping across multiple dirty guards', async () => {
  guardUnsavedChanges(() => true);
  guardUnsavedChanges(() => true);

  gotoMock.mockImplementation(async (url) => {
    const replayCancel = navigate('/settings', typeof url === 'string' ? url : url.href, 'goto');
    expect(replayCancel).not.toHaveBeenCalled();
  });

  const cancel = navigate('/settings', '/providers?tab=active');

  expect(cancel).toHaveBeenCalledTimes(2);
  expect(unsavedChangesPrompt.current).not.toBeNull();

  unsavedChangesPrompt.current!.finish(true);
  await vi.waitFor(() => expect(gotoMock).toHaveBeenCalledOnce());

  expect(gotoMock).toHaveBeenCalledWith(new URL('/providers?tab=active', 'http://console.test'));
  expect(unsavedChangesPrompt.current).toBeNull();

  // Subsequent navigation to the same URL is guarded again (one-shot bypass).
  const secondCancel = navigate('/settings', '/providers?tab=active');
  expect(secondCancel).toHaveBeenCalledTimes(2);
  expect(unsavedChangesPrompt.current).not.toBeNull();
});

it('resolves confirmDiscardChanges immediately when clean and prompts when dirty', async () => {
  await expect(confirmDiscardChanges(false)).resolves.toBe(true);
  expect(unsavedChangesPrompt.current).toBeNull();

  const decision = confirmDiscardChanges(true);
  expect(unsavedChangesPrompt.current?.title).toBe('Discard unsaved changes?');
  unsavedChangesPrompt.current!.finish(true);
  await expect(decision).resolves.toBe(true);
});

it('asks before switching query-backed tabs when includeSearch is enabled', async () => {
  guardUnsavedChanges(() => true, { includeSearch: true });

  const cancel = navigate('/projects/p1?tab=models', '/projects/p1?tab=limits');

  expect(cancel).toHaveBeenCalledOnce();
  expect(unsavedChangesPrompt.current?.title).toBe('Discard unsaved changes?');

  unsavedChangesPrompt.current!.finish(false);
  await Promise.resolve();
  expect(unsavedChangesPrompt.current).toBeNull();
  expect(gotoMock).not.toHaveBeenCalled();
});

it('skips prompting when query string is unchanged even with includeSearch', () => {
  guardUnsavedChanges(() => true, { includeSearch: true });

  const cancel = navigate('/projects/p1?tab=models', '/projects/p1?tab=models');

  expect(unsavedChangesPrompt.current).toBeNull();
  expect(cancel).not.toHaveBeenCalled();
});

it('prompts only once when multiple guards are dirty on a tab switch', async () => {
  guardUnsavedChanges(() => true, { includeSearch: true });
  guardUnsavedChanges(() => true, { includeSearch: true });

  const cancel = navigate('/projects/p1?tab=models', '/projects/p1?tab=end-users');

  expect(cancel).toHaveBeenCalledTimes(2);
  expect(unsavedChangesPrompt.current?.title).toBe('Discard unsaved changes?');

  unsavedChangesPrompt.current!.finish(false);
  await Promise.resolve();
  expect(unsavedChangesPrompt.current).toBeNull();
});
