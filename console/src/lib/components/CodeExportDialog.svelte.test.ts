import { createRawSnippet, flushSync } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import { mountWithState } from '#test/mount.js';
import CodeExportDialog, { EXPORT_LANGUAGES, type ExportLanguage } from './CodeExportDialog.svelte';

describe('CodeExportDialog', () => {
  it('renders language switcher, CodeBlock accessibility attributes, metadata pills, note, controls, and notice', () => {
    const controls = createRawSnippet(() => ({
      render: () => '<div data-testid="custom-controls">Lane selector</div>'
    }));
    const notice = createRawSnippet(() => ({
      render: () => '<div data-testid="custom-notice">Validation warning</div>'
    }));

    const props = $state({
      description: 'Copy a runnable snippet.',
      languageGroupName: 'test-export-language',
      language: 'curl' as ExportLanguage,
      snippet: 'curl -X POST https://gateway.example.com/v1/chat/completions',
      badges: ['openai', ' ', 'openai'],
      metaNote: 'Template only · uses $OLP_API_KEY',
      controls,
      notice,
      onClose: vi.fn()
    });

    const { target } = mountWithState(CodeExportDialog, props, { attach: true });

    const radios = Array.from(target.querySelectorAll<HTMLInputElement>('input[type="radio"]'));
    expect(radios.map((radio) => radio.value)).toEqual(EXPORT_LANGUAGES.map((item) => item.value));
    expect(radios.every((radio) => radio.name === 'test-export-language')).toBe(true);
    expect(radios[0]?.checked).toBe(true);

    expect(target.querySelector('[data-testid="custom-controls"]')?.textContent).toBe('Lane selector');
    expect(target.querySelector('[data-testid="custom-notice"]')?.textContent).toBe('Validation warning');

    const pills = Array.from(target.querySelectorAll('.surface-pill')).map((el) => el.textContent?.trim());
    expect(pills).toEqual(['openai', 'openai']);
    expect(target.querySelector('.template-note')?.textContent?.trim()).toBe('Template only · uses $OLP_API_KEY');

    const codeBlock = target.querySelector<HTMLElement>('[data-testid="export-code-snippet"]');
    expect(codeBlock).not.toBeNull();
    expect(codeBlock?.tagName).toBe('PRE');
    expect(codeBlock?.classList.contains('code-block')).toBe(true);
    expect(codeBlock?.getAttribute('role')).toBe('region');
    expect(codeBlock?.getAttribute('aria-label')).toBe('Exported code snippet');
    expect(codeBlock?.getAttribute('tabindex')).toBe('0');
    expect(codeBlock?.style.maxHeight).toBe('26rem');
    expect(codeBlock?.textContent?.trim()).toBe('curl -X POST https://gateway.example.com/v1/chat/completions');

    const pythonRadio = target.querySelector<HTMLInputElement>('input[type="radio"][value="python"]')!;
    pythonRadio.click();
    flushSync();
    expect(pythonRadio.checked).toBe(true);
    expect(props.language).toBe('python');

    const tsRadio = target.querySelector<HTMLInputElement>('input[type="radio"][value="typescript"]')!;
    tsRadio.click();
    flushSync();
    expect(tsRadio.checked).toBe(true);
    expect(props.language).toBe('typescript');

    props.snippet = 'const response = await fetch(...);';
    flushSync();
    expect(codeBlock?.textContent?.trim()).toBe('const response = await fetch(...);');
  });

  it('ignores unexpected language values via the radio type guard', () => {
    const customLanguages = [
      ...EXPORT_LANGUAGES,
      { value: 'ruby' as unknown as ExportLanguage, label: 'Ruby' }
    ] as const;

    const props = $state({
      description: 'Copy a runnable snippet.',
      languageGroupName: 'guard-export-language',
      language: 'python' as ExportLanguage,
      languages: customLanguages,
      snippet: 'import os',
      onClose: vi.fn()
    });

    const { target } = mountWithState(CodeExportDialog, props, { attach: true });

    const pythonRadio = target.querySelector<HTMLInputElement>('input[type="radio"][value="python"]')!;
    const rubyRadio = target.querySelector<HTMLInputElement>('input[type="radio"][value="ruby"]')!;
    expect(pythonRadio.checked).toBe(true);
    expect(props.language).toBe('python');

    rubyRadio.click();
    flushSync();

    expect(props.language).toBe('python');
  });

  it('renders only the fallback snippet inside .export-body.stack when fallback is provided', () => {
    const fallback = createRawSnippet(() => ({
      render: () => '<div data-testid="export-fallback">Unsupported operation</div>'
    }));
    const controls = createRawSnippet(() => ({
      render: () => '<div data-testid="custom-controls">Hidden controls</div>'
    }));
    const notice = createRawSnippet(() => ({ render: () => '<div data-testid="custom-notice">Hidden notice</div>' }));

    const { target } = mountWithState(
      CodeExportDialog,
      {
        description: 'Fallback description.',
        languageGroupName: 'fallback-export-language',
        snippet: 'should not render',
        badges: ['openai'],
        metaNote: 'Hidden note',
        controls,
        notice,
        fallback,
        onClose: vi.fn()
      },
      { attach: true }
    );

    const body = target.querySelector('.export-body.stack');
    expect(body).not.toBeNull();
    expect(body?.querySelector('[data-testid="export-fallback"]')?.textContent).toBe('Unsupported operation');
    expect(target.querySelector('input[type="radio"]')).toBeNull();
    expect(target.querySelector('[data-testid="export-code-snippet"]')).toBeNull();
    expect(target.querySelector('[data-testid="custom-controls"]')).toBeNull();
    expect(target.querySelector('[data-testid="custom-notice"]')).toBeNull();
    expect(target.querySelector('.surface-pill')).toBeNull();
  });
});
