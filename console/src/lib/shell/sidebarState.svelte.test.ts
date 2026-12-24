import { describe, expect, it } from 'vitest';
import { createSidebarState, parseSectionPreferences } from './sidebarState.svelte';

function memoryStorage(initial: Record<string, string> = {}) {
  const values = new Map(Object.entries(initial));
  return {
    getItem: (key: string) => values.get(key) ?? null,
    setItem: (key: string, value: string) => void values.set(key, value),
    removeItem: (key: string) => void values.delete(key)
  };
}

describe('sidebarState', () => {
  it('uses section defaultExpanded values on first visit', () => {
    const state = createSidebarState({ storage: () => memoryStorage() });

    expect(state.isExpanded({ id: 'gateway', defaultExpanded: true })).toBe(true);
    expect(state.isExpanded({ id: 'observe', defaultExpanded: true })).toBe(true);
    expect(state.isExpanded({ id: 'spend', defaultExpanded: true })).toBe(true);
    expect(state.isExpanded({ id: 'access', defaultExpanded: false })).toBe(false);
  });

  it('persists toggled section states across reloads', () => {
    const storage = memoryStorage();
    const first = createSidebarState({ storage: () => storage });

    first.toggle({ id: 'access', defaultExpanded: false });
    first.toggle({ id: 'spend', defaultExpanded: true });

    expect(first.isExpanded({ id: 'access', defaultExpanded: false })).toBe(true);
    expect(first.isExpanded({ id: 'spend', defaultExpanded: true })).toBe(false);

    const reloaded = createSidebarState({ storage: () => storage });
    expect(reloaded.isExpanded({ id: 'access', defaultExpanded: false })).toBe(true);
    expect(reloaded.isExpanded({ id: 'spend', defaultExpanded: true })).toBe(false);
    expect(reloaded.isExpanded({ id: 'gateway', defaultExpanded: true })).toBe(true);
  });

  it('auto-expands a collapsed section without overwriting persisted user preferences', () => {
    const storage = memoryStorage();
    const state = createSidebarState({ storage: () => storage });

    state.expand('access');
    expect(state.isExpanded({ id: 'access', defaultExpanded: false })).toBe(true);

    const reloaded = createSidebarState({ storage: () => storage });
    expect(reloaded.isExpanded({ id: 'access', defaultExpanded: false })).toBe(false);
  });

  it('falls back safely when stored JSON is malformed or non-boolean', () => {
    expect(parseSectionPreferences('not-json')).toEqual({});
    expect(parseSectionPreferences('[]')).toEqual({});
    expect(parseSectionPreferences(JSON.stringify({ access: true, gateway: 'yes', spend: 0 }))).toEqual({
      access: true
    });
  });

  it('still toggles sections when the browser blocks storage', () => {
    const state = createSidebarState({
      storage: () => {
        throw new DOMException('blocked', 'SecurityError');
      }
    });

    expect(state.isExpanded({ id: 'access', defaultExpanded: false })).toBe(false);
    state.toggle({ id: 'access', defaultExpanded: false });
    expect(state.isExpanded({ id: 'access', defaultExpanded: false })).toBe(true);
  });
});
