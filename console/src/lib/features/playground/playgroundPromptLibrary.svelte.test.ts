import { flushSync } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { Publication, Revision } from '#lib/features/agents/publications/publicationApi.js';
import { authLifecycle } from '#lib/session/lifecycle.js';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountState, mountWithState, setFieldValue } from '#test/mount.js';
import PlaygroundComposer from './PlaygroundComposer.svelte';
import PlaygroundPromptBar from './PlaygroundPromptBar.svelte';
import PlaygroundSavePromptDialog from './PlaygroundSavePromptDialog.svelte';
import { PlaygroundState } from './playgroundState.svelte';
import { playgroundResponse } from './test/fixtures';

function establishUser(role: 'owner' | 'viewer', id = `user-${role}`) {
  authLifecycle.establishSession({
    user: {
      id,
      email: `${role}@example.com`,
      display_name: role === 'owner' ? 'Owner User' : 'Viewer User',
      role,
      access_scope: 'global',
      operations: role === 'owner' ? ['read', 'configure', 'playground'] : ['read', 'playground']
    },
    csrf_token: 'fixture-csrf'
  });
}

const samplePrompt: Publication = {
  id: 'prompt-1',
  project_id: 'proj-1',
  kind: 'prompt',
  name: 'Support Triage',
  etag: 'etag-1',
  revision_id: null,
  retired: false,
  draft: {
    project_id: 'proj-1',
    name: 'Support Triage',
    prompt: {
      messages: [
        { role: 'system', content: 'You are {{persona}}.' },
        { role: 'user', content: 'Help {{customer}} with {{topic}}.' }
      ],
      variable_schema: {
        type: 'object',
        properties: { persona: { type: 'string' }, customer: { type: 'string' }, topic: { type: 'string' } },
        required: ['persona', 'customer'],
        additionalProperties: false
      },
      default_parameters: { temperature: 0.25, top_p: 0.9, max_output_tokens: 512 }
    }
  }
};

const sampleRevision: Revision = {
  id: 'rev-11112222',
  publication_id: 'prompt-1',
  project_id: 'proj-1',
  kind: 'prompt',
  digest: 'sha256:abc',
  current: true,
  labels: ['staging'],
  definition: samplePrompt.draft
};

afterEach(() => {
  authLifecycle.reset();
});

describe('Playground prompt library integration', () => {
  it('loads a saved prompt, validates required variables, and substitutes single-pass without overwriting placeholders', async () => {
    const capturedRequests: Array<Record<string, unknown>> = [];

    serve(
      async (request) => {
        const path = new URL(request.url).pathname;
        if (request.method === 'GET' && path === '/api/v1/routes') return json({ items: [], next_cursor: null });
        if (request.method === 'GET' && path === '/api/v1/prompts') {
          return json({
            items: [
              {
                id: samplePrompt.id,
                project_id: samplePrompt.project_id,
                kind: 'prompt',
                name: samplePrompt.name,
                etag: samplePrompt.etag,
                revision_id: samplePrompt.revision_id,
                retired: false
              }
            ],
            next_cursor: null
          });
        }
        if (request.method === 'GET' && path === '/api/v1/prompts/prompt-1') return json(samplePrompt);
        if (request.method === 'POST' && path === '/api/v1/playground') {
          capturedRequests.push((await request.json()) as Record<string, unknown>);
          return json(playgroundResponse('ok'));
        }
        return json({ title: `Unexpected ${request.method} ${path}`, status: 404 }, 404);
      },
      ['read', 'configure', 'playground']
    );

    const mounted = mountState(() => new PlaygroundState({ route: 'support-chat' }));
    const playground = mounted.value;
    const { target } = mountWithState(PlaygroundComposer, { playground }, { attach: true });

    await eventually(() => {
      const select = target.querySelector<HTMLSelectElement>('[data-testid="prompt-library-bar"] select');
      expect(select?.options.length).toBeGreaterThan(1);
    });

    const select = target.querySelector<HTMLSelectElement>('[data-testid="prompt-library-bar"] select')!;
    playground.addInputAttachments([{ url: 'https://example.com/previous.png' }]);
    expect(playground.inputAttachments).toHaveLength(1);
    setFieldValue(select, 'prompt-1', 'change');

    await eventually(() => {
      expect(playground.systemPrompt).toBe('You are {{persona}}.');
      expect(playground.input).toBe('Help {{customer}} with {{topic}}.');
      expect(playground.temperature).toBe('0.25');
      expect(playground.topP).toBe('0.9');
      expect(playground.maxOutputTokens).toBe('512');
    });

    expect(playground.inputAttachments).toEqual([]);

    // Submitting before filling required variables fails inline validation
    await playground.submit(new SubmitEvent('submit', { cancelable: true }));
    flushSync();
    expect(playground.validationField).toBe('variables');
    expect(playground.promptLibrary.missingVariables).toEqual(['persona', 'customer']);
    expect(capturedRequests).toHaveLength(0);

    // Fill required variables, including a value containing another placeholder to verify single-pass rendering
    playground.promptLibrary.setVariableValue('persona', '{{customer}} advisor');
    playground.promptLibrary.setVariableValue('customer', 'Acme Corp');
    playground.promptLibrary.setVariableValue('topic', 'SSO setup');
    const attachment = { url: 'https://example.com/current.png' };
    playground.addInputAttachments([attachment]);
    flushSync();

    await playground.submit(new SubmitEvent('submit', { cancelable: true }));
    await eventually(() => expect(capturedRequests).toHaveLength(1));

    expect(capturedRequests[0]?.system).toBe('You are {{customer}} advisor.');
    expect(capturedRequests[0]?.input).toBe('Help Acme Corp with SSO setup.');
    expect(capturedRequests[0]?.attachments).toEqual([attachment]);
    expect(playground.messages[0]?.attachments).toEqual([attachment]);
    // Raw template placeholders stay intact in editor state
    expect(playground.systemPrompt).toBe('You are {{persona}}.');
    expect(playground.messages[0]?.content).toBe('Help {{customer}} with {{topic}}.');
  });

  it('substitutes variables in Compare mode without mutating shared system prompt', async () => {
    const capturedRequests: Array<Record<string, unknown>> = [];

    serve(
      async (request) => {
        const path = new URL(request.url).pathname;
        if (request.method === 'GET' && path === '/api/v1/routes') return json({ items: [], next_cursor: null });
        if (request.method === 'GET' && path === '/api/v1/prompts') return json({ items: [], next_cursor: null });
        if (request.method === 'GET' && path === '/api/v1/prompts/prompt-1') return json(samplePrompt);
        if (request.method === 'GET' && path === '/api/v1/prompts/prompt-1/revisions/rev-11112222') {
          return json(sampleRevision);
        }
        if (request.method === 'POST' && path === '/api/v1/playground') {
          capturedRequests.push((await request.json()) as Record<string, unknown>);
          return json(playgroundResponse('ok'));
        }
        return json({ title: `Unexpected ${request.method} ${path}`, status: 404 }, 404);
      },
      ['read', 'configure', 'playground']
    );

    const mounted = mountState(() => new PlaygroundState({ prompt: 'prompt-1', revision: 'rev-11112222' }));
    const playground = mounted.value;
    playground.setViewMode('compare');
    playground.compare.streamEnabled = false;
    playground.compare.lanes[0]!.model = 'route-a';
    playground.compare.lanes[1]!.model = 'route-b';

    await eventually(() => {
      expect(playground.promptLibrary.loadedRevision?.id).toBe('rev-11112222');
      expect(playground.systemPrompt).toBe('You are {{persona}}.');
    });

    playground.compare.followUpInput = 'Help {{customer}} with {{topic}}.';
    playground.promptLibrary.setVariableValue('persona', 'concise agent');
    playground.promptLibrary.setVariableValue('customer', 'Beta LLC');
    playground.promptLibrary.setVariableValue('topic', 'rate limits');

    await playground.compare.submit(new SubmitEvent('submit', { cancelable: true }));
    await eventually(() => expect(capturedRequests).toHaveLength(2));

    for (const req of capturedRequests) {
      expect(req.system).toBe('You are concise agent.');
      expect(req.messages).toEqual([{ role: 'user', content: 'Help Beta LLC with rate limits.' }]);
    }
    expect(playground.systemPrompt).toBe('You are {{persona}}.');
  });

  it('allows read-only viewers to load prompts while hiding Save to prompt library controls', () => {
    serve((request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/routes' || path === '/api/v1/prompts') return json({ items: [], next_cursor: null });
      return json({ title: 'Not found', status: 404 }, 404);
    });
    establishUser('viewer');

    const mounted = mountState(() => new PlaygroundState());
    const { target } = mountWithState(PlaygroundComposer, { playground: mounted.value }, { attach: true });

    expect(mounted.value.promptLibrary.canRead).toBe(true);
    expect(mounted.value.promptLibrary.canManage).toBe(false);
    expect(target.querySelector('[data-testid="prompt-library-bar"]')).not.toBeNull();
    expect(findButton(target, 'Save to prompt library')).toBeUndefined();
  });

  it('saves, publishes, and labels a prompt draft and handles ETag 412 conflicts without losing edits', async () => {
    let conflictOnce = true;
    const savedBodies: Array<Record<string, unknown>> = [];
    const labeledRevisions: Array<Record<string, unknown>> = [];

    const updatedPub: Publication = { ...samplePrompt, etag: 'etag-2' };
    const publishedPub: Publication = { ...updatedPub, etag: 'etag-3', revision_id: 'rev-new-9999' };

    serve(
      async (request) => {
        const path = new URL(request.url).pathname;
        if (request.method === 'GET' && path === '/api/v1/routes') return json({ items: [], next_cursor: null });
        if (request.method === 'GET' && path === '/api/v1/prompts') return json({ items: [], next_cursor: null });
        if (request.method === 'GET' && path === '/api/v1/project-memberships') {
          return json({ items: [{ id: 'proj-1', name: 'Core' }] });
        }
        if (request.method === 'GET' && path === '/api/v1/prompts/prompt-1') {
          return json(conflictOnce ? samplePrompt : updatedPub);
        }
        if (request.method === 'PUT' && path === '/api/v1/prompts/prompt-1') {
          if (conflictOnce) {
            conflictOnce = false;
            return json(
              {
                type: 'https://openllmproxy.dev/problems/etag_mismatch',
                title: 'Precondition Failed',
                status: 412,
                detail: 'The prompt was updated elsewhere.'
              },
              412
            );
          }
          savedBodies.push((await request.json()) as Record<string, unknown>);
          return json(updatedPub);
        }
        if (request.method === 'POST' && path === '/api/v1/prompts/prompt-1/publish') return json(publishedPub);
        if (request.method === 'PUT' && path === '/api/v1/prompts/prompt-1/labels/production') {
          labeledRevisions.push((await request.json()) as Record<string, unknown>);
          return json({ ...publishedPub, etag: 'etag-4' });
        }
        return json({ title: `Unexpected ${request.method} ${path}`, status: 404 }, 404);
      },
      ['read', 'configure', 'playground']
    );

    const mounted = mountState(() => new PlaygroundState());
    const playground = mounted.value;
    await playground.promptLibrary.loadPrompt('prompt-1');
    playground.systemPrompt = 'Updated {{persona}} instructions';

    const onClose = vi.fn();
    const { target } = mountWithState(PlaygroundSavePromptDialog, { playground, onClose }, { attach: true });

    // First save hits 412 ETag conflict
    clickButton(target, 'Update draft');
    await eventually(() => {
      expect(target.textContent).toContain('Version conflict detected');
      expect(findButton(target, 'Reload latest version')).toBeTruthy();
    });

    // Reload latest server version refreshes ETag while preserving unsaved Playground edits
    clickButton(target, 'Reload latest version');
    await eventually(() => {
      expect(playground.promptLibrary.loadedPublication?.etag).toBe('etag-2');
      expect(target.textContent).not.toContain('Version conflict detected');
    });
    expect(playground.systemPrompt).toBe('Updated {{persona}} instructions');

    // Enable publish + production label and retry save
    const publishCheckbox = target.querySelector<HTMLInputElement>('input[type="checkbox"]')!;
    publishCheckbox.click();
    flushSync();

    const labelSelect = Array.from(target.querySelectorAll<HTMLSelectElement>('select')).at(-1)!;
    setFieldValue(labelSelect, 'production', 'change');

    clickButton(target, 'Update draft');
    await eventually(() => expect(onClose).toHaveBeenCalledTimes(1));

    expect(savedBodies).toHaveLength(1);
    expect(labeledRevisions).toEqual([{ revision_id: 'rev-new-9999' }]);
    expect(playground.promptLibrary.publishedPrompt).toEqual({
      id: 'prompt-1',
      name: 'Support Triage',
      revisionId: 'rev-new-9999',
      labels: ['production']
    });
  });

  it('returns the picker to the loaded prompt when loading another one fails', async () => {
    serve((request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/routes') return json({ items: [], next_cursor: null });
      if (path === '/api/v1/prompts') {
        return json({ items: [samplePrompt, { ...samplePrompt, id: 'prompt-2', name: 'Gone' }], next_cursor: null });
      }
      if (path === '/api/v1/prompts/prompt-1') return json(samplePrompt);
      return json({ title: 'Not found', status: 404 }, 404);
    });
    establishUser('owner');
    const playground = mountState(() => new PlaygroundState()).value;
    const { target } = mountWithState(PlaygroundPromptBar, { promptLibrary: playground.promptLibrary });
    const picker = target.querySelector('select')!;
    await eventually(() => expect(picker.options).toHaveLength(3));

    setFieldValue(picker, 'prompt-1', 'change');
    await eventually(() => expect(playground.promptLibrary.loadedPublication?.id).toBe('prompt-1'));
    setFieldValue(picker, 'prompt-2', 'change');
    await eventually(() => {
      expect(playground.promptLibrary.loadError).not.toBe('');
      expect(picker.value).toBe('prompt-1');
    });
  });

  it('resets loaded prompt metadata and variable values on principal change', async () => {
    serve((request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/routes' || path === '/api/v1/prompts') return json({ items: [], next_cursor: null });
      if (path === '/api/v1/prompts/prompt-1') return json(samplePrompt);
      return json({ title: 'Not found', status: 404 }, 404);
    });
    establishUser('owner', 'user-1');

    const mounted = mountState(() => new PlaygroundState());
    const playground = mounted.value;
    await playground.promptLibrary.loadPrompt('prompt-1');
    playground.promptLibrary.setVariableValue('persona', 'helper');
    expect(playground.promptLibrary.loadedPublication?.id).toBe('prompt-1');
    expect(playground.promptLibrary.variableValues.persona).toBe('helper');

    establishUser('owner', 'user-2');
    flushSync();

    expect(playground.promptLibrary.loadedPublication).toBeNull();
    expect(playground.promptLibrary.selectedPromptId).toBe('');
    expect(playground.promptLibrary.variableValues).toEqual({});
  });
});
