import { describe, expect, it } from 'vitest';
import { createTheme, type ThemeEnvironment } from './theme.svelte';

function memoryStorage(initial: Record<string, string> = {}) {
  const values = new Map(Object.entries(initial));
  return {
    getItem: (key: string) => values.get(key) ?? null,
    setItem: (key: string, value: string) => void values.set(key, value),
    removeItem: (key: string) => void values.delete(key)
  };
}

function colorMeta(scheme: 'light' | 'dark') {
  const meta = document.createElement('meta');
  meta.dataset.scheme = scheme;
  meta.media = `(prefers-color-scheme: ${scheme})`;
  return meta;
}

function environment(storage: ThemeEnvironment['storage']) {
  const metas = [colorMeta('light'), colorMeta('dark')];
  return {
    storage,
    root: document.createElement('html'),
    colorMetas: () => metas,
    media: () => metas.map((meta) => meta.media)
  };
}

describe('theme', () => {
  it('applies a chosen theme and restores it for the next visit', () => {
    const storage = memoryStorage();
    const first = environment(() => storage);
    createTheme(first).select('dark');

    expect(first.root.dataset.theme).toBe('dark');
    expect(first.media()).toEqual(['not all', 'all']);
    expect(createTheme(environment(() => storage)).choice).toBe('dark');
  });

  it('returns control to the operating system', () => {
    const storage = memoryStorage();
    const view = environment(() => storage);
    const theme = createTheme(view);
    theme.select('light');
    theme.select('system');

    expect(view.root.dataset.theme).toBeUndefined();
    expect(view.media()).toEqual([
      '(prefers-color-scheme: light)',
      '(prefers-color-scheme: dark)'
    ]);
    expect(createTheme(environment(() => storage)).choice).toBe('system');
  });

  it('follows the operating system when the stored value is unknown', () => {
    const storage = memoryStorage({ 'olp-theme': 'sepia' });

    expect(createTheme(environment(() => storage)).choice).toBe('system');
  });

  it('still switches themes when the browser blocks storage', () => {
    const view = environment(() => {
      throw new DOMException('blocked', 'SecurityError');
    });
    const theme = createTheme(view);
    expect(theme.choice).toBe('system');

    theme.select('dark');

    expect(theme.choice).toBe('dark');
    expect(view.root.dataset.theme).toBe('dark');
  });
});
