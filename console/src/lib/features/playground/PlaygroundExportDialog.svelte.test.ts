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

  it('toggles between expanded messages and published olp_prompt reference when a published prompt is loaded', () => {
    const playground = makePlayground({
      viewMode: 'single',
      composer: 'basic',
      model: 'support-chat',
      systemPrompt: 'Help {{customer}}',
      input: 'Check {{order_id}}',
      promptLibrary: {
        publishedPrompt: {
          id: 'prompt-123',
          name: 'Support reply',
          revisionId: 'rev-abc12345',
          labels: ['production']
        },
        renderText: (text: string) => text.replace('{{customer}}', 'Acme').replace('{{order_id}}', 'ORD-9'),
        renderMessages: (messages: Array<{ role: string; content: string }>) =>
          messages.map((message) => ({
            ...message,
            content: message.content.replace('{{customer}}', 'Acme').replace('{{order_id}}', 'ORD-9')
          })),
        exportVariableValues: () => ({ customer: 'Acme', order_id: 'ORD-9' })
      }
    });

    const { target } = mountWithState(
      PlaygroundExportDialog,
      { playground: playground as unknown as PlaygroundState, onClose: vi.fn() },
      { attach: true }
    );

    const snippet = target.querySelector<HTMLElement>('[data-testid="export-code-snippet"]')!;
    expect(snippet.textContent).toContain('Help Acme');
    expect(snippet.textContent).toContain('Check ORD-9');
    expect(snippet.textContent).not.toContain('olp_prompt');

    const refRadio = target.querySelector<HTMLInputElement>('input[type="radio"][value="reference"]')!;
    refRadio.click();
    flushSync();

    expect(snippet.textContent).toContain('"olp_prompt"');
    expect(snippet.textContent).toContain('"id": "prompt-123"');
    expect(snippet.textContent).toContain('"revision_id": "rev-abc12345"');
    expect(snippet.textContent).toContain('"customer": "Acme"');
    expect(snippet.textContent).not.toContain('"messages"');

    const targetSelect = target.querySelector<HTMLSelectElement>('[data-testid="export-prompt-controls"] select')!;
    setFieldValue(targetSelect, 'production', 'change');
    expect(snippet.textContent).toContain('"label": "production"');
    expect(snippet.textContent).not.toContain('"revision_id"');
  });
});
