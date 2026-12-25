import { flushSync } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import { mountWithState, setFieldValue } from '#test/mount.js';
import PlaygroundExportDialog from './PlaygroundExportDialog.svelte';
import type { PlaygroundState } from './playgroundState.svelte';

function makePlayground(overrides: Record<string, unknown> = {}) {
  const state = $state({
    viewMode: 'compare' as 'single' | 'compare',
    surface: 'openai' as const,
    model: 'single-route',
    systemPrompt: 'Be concise.',
    temperature: '0.2',
    topP: '',
    maxOutputTokens: '256',
    streamEnabled: true,
    input: '',
    messages: [],
    compare: {
      streamEnabled: true,
      followUpInput: 'Explain HTTP/3',
      lanes: [
        { id: 'lane-1', model: 'route-alpha', messages: [] },
        { id: 'lane-2', model: 'route-beta', messages: [] }
      ]
    },
    ...overrides
  });
  return state;
}

describe('PlaygroundExportDialog accessibility', () => {
  it('renders the exported snippet via CodeBlock with region role, label, tabindex, and maxHeight', () => {
    const playground = makePlayground();
    const onClose = vi.fn();

    const { target } = mountWithState(
      PlaygroundExportDialog,
      { playground: playground as unknown as PlaygroundState, onClose },
      { attach: true }
    );

    const snippet = target.querySelector<HTMLElement>('[data-testid="export-code-snippet"]');
    expect(snippet).not.toBeNull();
    expect(snippet?.tagName).toBe('PRE');
    expect(snippet?.classList.contains('code-block')).toBe(true);
    expect(snippet?.getAttribute('role')).toBe('region');
    expect(snippet?.getAttribute('aria-label')).toBe('Exported code snippet');
    expect(snippet?.getAttribute('tabindex')).toBe('0');
    expect(snippet?.style.maxHeight).toBe('26rem');
    expect(snippet?.textContent).toContain('route-alpha');

    // Switching route lane keeps the CodeBlock focusable and updates snippet content.
    const select = target.querySelector<HTMLSelectElement>('select')!;
    setFieldValue(select, '1', 'change');
    expect(snippet?.textContent).toContain('route-beta');
    expect(snippet?.getAttribute('tabindex')).toBe('0');

    // Switching export language keeps the CodeBlock focusable and updates snippet content.
    const pythonRadio = target.querySelector<HTMLInputElement>('input[type="radio"][value="python"]')!;
    pythonRadio.click();
    flushSync();
    expect(snippet?.textContent).toContain('import');
    expect(snippet?.getAttribute('role')).toBe('region');
    expect(snippet?.getAttribute('tabindex')).toBe('0');
  });
});
