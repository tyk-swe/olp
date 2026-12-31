import { describe, expect, it, vi } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findControl, mountState, mountWithState, reportedError, setFieldValue } from '#test/mount.js';
import PlaygroundSavePromptDialog from './PlaygroundSavePromptDialog.svelte';
import { PlaygroundState } from './playgroundState.svelte.js';

describe('PlaygroundSavePromptDialog', () => {
  it('links inline validation errors for Prompt name and Project, renders required legend, and clears on edit', async () => {
    serve(
      (request) => {
        const path = new URL(request.url).pathname;
        if (path === '/api/v1/routes' || path === '/api/v1/prompts') return json({ items: [], next_cursor: null });
        if (path === '/api/v1/project-memberships')
          return json({ items: [{ id: 'proj-1', name: 'Core' }], next_cursor: null });
        return json({ title: 'Not found', status: 404 }, 404);
      },
      ['read', 'configure', 'playground']
    );

    const mounted = mountState(() => new PlaygroundState());
    const playground = mounted.value;
    playground.systemPrompt = 'Be concise.';

    const { target } = mountWithState(PlaygroundSavePromptDialog, { playground, onClose: vi.fn() }, { attach: true });

    const nameInput = findControl(target, 'Prompt name', HTMLInputElement);
    const projectSelect = findControl(target, 'Project', HTMLSelectElement);

    await eventually(() => expect(projectSelect.value).toBe('proj-1'));

    expect(target.textContent).toContain('Fields marked with * are required.');
    expect(target.querySelector('form')?.hasAttribute('novalidate')).toBe(true);
    expect(nameInput.required).toBe(true);
    expect(projectSelect.required).toBe(true);

    setFieldValue(projectSelect, '', 'change');
    clickButton(target, 'Create prompt');

    await eventually(() => {
      expect(reportedError(nameInput)).toBe('Enter a prompt name.');
      expect(reportedError(projectSelect)).toBe('Choose a project for this prompt.');
    });
    expect(target.querySelector('[id$="-save-error"]')).toBeNull();
    expect(document.activeElement).toBe(nameInput);

    setFieldValue(nameInput, 'Concise Assistant');
    expect(reportedError(nameInput)).toBeUndefined();
    expect(nameInput.getAttribute('aria-invalid')).toBeNull();

    setFieldValue(projectSelect, 'proj-1', 'change');
    expect(reportedError(projectSelect)).toBeUndefined();
    expect(projectSelect.getAttribute('aria-invalid')).toBeNull();
  });

  it('keeps form-level errors such as empty messages in the dialog save-error block', async () => {
    serve(
      (request) => {
        const path = new URL(request.url).pathname;
        if (path === '/api/v1/routes' || path === '/api/v1/prompts') return json({ items: [], next_cursor: null });
        if (path === '/api/v1/project-memberships')
          return json({ items: [{ id: 'proj-1', name: 'Core' }], next_cursor: null });
        return json({ title: 'Not found', status: 404 }, 404);
      },
      ['read', 'configure', 'playground']
    );

    const mounted = mountState(() => new PlaygroundState());
    const playground = mounted.value;
    playground.systemPrompt = '';
    playground.input = '';

    const { target } = mountWithState(PlaygroundSavePromptDialog, { playground, onClose: vi.fn() }, { attach: true });

    const nameInput = findControl(target, 'Prompt name', HTMLInputElement);
    const projectSelect = findControl(target, 'Project', HTMLSelectElement);
    await eventually(() => expect(projectSelect.value).toBe('proj-1'));

    setFieldValue(nameInput, 'Empty Prompt');
    clickButton(target, 'Create prompt');

    await eventually(() =>
      expect(target.querySelector('[id$="-save-error"]')?.textContent?.trim()).toBe(
        'Add a system prompt or at least one message before saving.'
      )
    );
    expect(reportedError(nameInput)).toBeUndefined();
    expect(reportedError(projectSelect)).toBeUndefined();
  });
});
