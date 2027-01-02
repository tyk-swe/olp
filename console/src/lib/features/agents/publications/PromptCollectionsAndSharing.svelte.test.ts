import { flushSync } from 'svelte';
import { expect, it, vi } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import type { PromptCollection, PromptShare } from '#lib/domain/publications/api.js';
import type { Publication } from './publicationApi.js';
import PublicationsPage from './PublicationsPage.svelte';
import PromptForkDialog from './PromptForkDialog.svelte';
import PromptShareDialog from './PromptShareDialog.svelte';

const projectA = '0192cf87-d4ab-7f2e-a8b1-c2d3e4f50001';
const projectB = '0192cf87-d4ab-7f2e-a8b1-c2d3e4f50002';
const orgA = '0192cf87-d4ab-7f2e-a8b1-c2d3e4f50010';
const colBilling = '0192cf87-d4ab-7f2e-a8b1-c2d3e4f50101';
const colRefunds = '0192cf87-d4ab-7f2e-a8b1-c2d3e4f50102';
const pubOwnedId = '0192cf87-d4ab-7f2e-a8b1-c2d3e4f50201';
const pubSharedId = '0192cf87-d4ab-7f2e-a8b1-c2d3e4f50202';
const pubForkedId = '0192cf87-d4ab-7f2e-a8b1-c2d3e4f50203';
const colCreatedId = '0192cf87-d4ab-7f2e-a8b1-c2d3e4f50103';
const revId = '0192cf87-d4ab-7f2e-a8b1-c2d3e4f50301';

const collections: PromptCollection[] = [
  {
    id: colBilling,
    project_id: projectA,
    parent_id: null,
    name: 'Billing',
    description: 'Billing prompts',
    etag: 'etag-col-1',
    created_by: 'user-1',
    created_at: '2026-12-27T08:00:00Z',
    updated_at: '2026-12-27T08:00:00Z'
  },
  {
    id: colRefunds,
    project_id: projectA,
    parent_id: colBilling,
    name: 'Refunds',
    description: 'Refund flows',
    etag: 'etag-col-2',
    created_by: 'user-1',
    created_at: '2026-12-27T08:05:00Z',
    updated_at: '2026-12-27T08:05:00Z'
  }
];

const sharedPrompt: Publication = {
  id: pubSharedId,
  project_id: projectB,
  kind: 'prompt',
  name: 'Global System Guard',
  retired: false,
  revision_id: revId,
  etag: 'etag-shared-1',
  shared: true,
  draft: {
    project_id: projectB,
    name: 'Global System Guard',
    prompt: {
      messages: [{ role: 'system', content: 'Always verify customer identity.' }],
      variable_schema: { type: 'object', properties: {}, required: [], additionalProperties: false }
    }
  }
};

const ownedPrompt: Publication = {
  id: pubOwnedId,
  project_id: projectA,
  kind: 'prompt',
  name: 'Refund Reply',
  retired: false,
  revision_id: revId,
  etag: 'etag-owned-1',
  collection_id: colRefunds,
  draft: {
    project_id: projectA,
    name: 'Refund Reply',
    prompt: {
      messages: [{ role: 'user', content: 'Process refund for {{order}}' }],
      variable_schema: {
        type: 'object',
        properties: { order: { type: 'string' } },
        required: ['order'],
        additionalProperties: false
      }
    }
  }
};

it('filters prompts by collection and Shared with me, opens shared prompt in read-only mode, and forks it', async () => {
  let lastForkBody: Record<string, unknown> | null = null;
  const requestedPromptUrls: string[] = [];

  serve(
    routes({
      'GET /api/v1/project-memberships': () => ({ items: [{ id: projectA, name: 'Support', role: 'manager' }] }),
      'GET /api/v1/prompt-collections': () => ({ items: collections, next_cursor: null }),
      'POST /api/v1/prompt-collections': async (request) => {
        const body: unknown = await request.json();
        const name =
          body && typeof body === 'object' && 'name' in body && typeof body.name === 'string' ? body.name : '';
        return { ...collections[0], id: colCreatedId, parent_id: null, name };
      },
      'GET /api/v1/prompts': (request) => {
        const url = new URL(request.url);
        requestedPromptUrls.push(url.search);
        const scope = url.searchParams.get('scope');
        const col = url.searchParams.get('collection_id');
        if (scope === 'shared') {
          return {
            items: [
              {
                id: pubSharedId,
                project_id: projectB,
                kind: 'prompt',
                name: 'Global System Guard',
                etag: 'etag-shared-1',
                revision_id: revId,
                retired: false,
                shared: true
              }
            ],
            next_cursor: null
          };
        }
        if (col === colRefunds) {
          return {
            items: [
              {
                id: pubOwnedId,
                project_id: projectA,
                kind: 'prompt',
                name: 'Refund Reply',
                etag: 'etag-owned-1',
                revision_id: revId,
                retired: false,
                collection_id: colRefunds
              }
            ],
            next_cursor: null
          };
        }
        return {
          items: [
            {
              id: pubOwnedId,
              project_id: projectA,
              kind: 'prompt',
              name: 'Refund Reply',
              etag: 'etag-owned-1',
              revision_id: revId,
              retired: false,
              collection_id: colRefunds
            },
            {
              id: pubSharedId,
              project_id: projectB,
              kind: 'prompt',
              name: 'Global System Guard',
              etag: 'etag-shared-1',
              revision_id: revId,
              retired: false,
              shared: true
            }
          ],
          next_cursor: null
        };
      },
      'GET /api/v1/prompts/*': () => sharedPrompt,
      'GET /api/v1/prompts/*/revisions': () => ({ items: [], next_cursor: null }),
      'GET /api/v1/prompts/*/revisions/*': () => ({
        id: revId,
        publication_id: pubSharedId,
        project_id: projectB,
        kind: 'prompt',
        digest: 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
        current: true,
        labels: [],
        definition: sharedPrompt.draft
      }),
      'GET /api/v1/prompts/*/metrics': () => ({
        publication_id: pubSharedId,
        start: '2026-12-20T00:00:00Z',
        end: '2026-12-27T00:00:00Z',
        items: []
      }),
      'GET /api/v1/evals/runs': () => ({ items: [], next_cursor: null }),
      'POST /api/v1/prompts/*/fork': async (request) => {
        lastForkBody = (await request.json()) as Record<string, unknown>;
        return {
          ...ownedPrompt,
          id: pubForkedId,
          name: String(lastForkBody.name ?? 'Forked Prompt'),
          source_publication_id: pubSharedId,
          source_revision_id: revId,
          shared: false
        };
      }
    }),
    ['read', 'configure']
  );

  const view = mountWithState(PublicationsPage, { kind: 'prompts' }, { attach: true });

  await eventually(() => {
    expect(view.target.textContent).toContain('Billing');
    expect(view.target.textContent).toContain('Refunds');
    expect(view.target.textContent).toContain('Refund Reply');
    expect(view.target.textContent).toContain('Global System Guard');
  });

  // Creating a collection closes cleanly without a discard prompt
  clickButton(view.target, 'New collection');
  await eventually(() => {
    expect(document.querySelector('dialog[open]')).not.toBeNull();
  });
  const createDialog = document.querySelector('dialog[open]') as HTMLElement;
  setFieldValue(findControl(createDialog, 'Name'), 'Drafts');
  clickButton(createDialog, 'Create collection');
  await eventually(() => {
    expect(document.querySelector('dialog[open]')).toBeNull();
    expect(document.body.textContent).not.toContain('Discard unsaved changes?');
  });

  // Filter by collection
  clickButton(view.target, 'Refunds');
  await eventually(() => {
    expect(requestedPromptUrls.some((search) => search.includes(`collection_id=${colRefunds}`))).toBe(true);
  });

  // Switch to Shared with me
  clickButton(view.target, 'Shared with me');
  await eventually(() => {
    expect(requestedPromptUrls.some((search) => search.includes('scope=shared'))).toBe(true);
    expect(view.target.textContent).toContain('Global System Guard');
    expect(view.target.textContent).not.toContain('Refund Reply');
  });

  // Open shared prompt -> read-only mode
  const openBtn = findButton(view.target, 'Open Global System Guard') ?? findButton(view.target, 'Open');
  expect(openBtn).not.toBeNull();
  openBtn!.click();
  flushSync();

  await eventually(() => {
    expect(view.target.textContent).toContain('Shared prompt (read-only)');
    const saveBtn = findButton(view.target, 'Save draft');
    expect(saveBtn?.disabled).toBe(true);
    const forkBtn = findButton(view.target, 'Fork');
    expect(forkBtn?.disabled).toBe(false);
  });

  // Click Fork -> open dialog and submit
  clickButton(view.target, 'Fork');
  await eventually(() => {
    expect(document.body.textContent).toContain('Fork prompt');
  });

  const dialog = document.querySelector('dialog[open]') as HTMLElement;
  expect(dialog).not.toBeNull();
  const nameInput = findControl(dialog, 'Prompt name') as HTMLInputElement;
  expect(nameInput).not.toBeNull();
  expect(nameInput.value).toBe('Global System Guard (fork)');
  setFieldValue(nameInput, '');
  expect(nameInput.value).toBe('');
  setFieldValue(nameInput, 'Local System Guard');
  clickButton(dialog, 'Fork prompt');

  await eventually(() => {
    expect(lastForkBody).not.toBeNull();
    expect(lastForkBody?.project_id).toBe(projectA);
    expect(document.querySelector('dialog[open]')).toBeNull();
    expect(document.body.textContent).not.toContain('Discard unsaved changes?');
    expect(view.target.textContent).toContain(`Forked from prompt ${pubSharedId}`);
    const saveBtn = findButton(view.target, 'Save draft');
    expect(saveBtn?.disabled).toBe(false);
  });

  view.unmount();
});

it('lists, grants, and revokes prompt shares in PromptShareDialog', async () => {
  const shares: PromptShare[] = [
    {
      id: '0192cf87-d4ab-7f2e-a8b1-c2d3e4f50901',
      publication_id: pubOwnedId,
      target_project_id: projectB,
      target_name: 'Payments',
      created_by: 'user-1',
      created_at: '2026-12-27T08:00:00Z'
    }
  ];
  let createdBody: Record<string, unknown> | null = null;
  let revokedId = '';

  serve(
    routes({
      'GET /api/v1/prompts/*/shares': () => ({ items: [...shares], next_cursor: null }),
      'POST /api/v1/prompts/*/shares': async (request) => {
        createdBody = (await request.json()) as Record<string, unknown>;
        const added: PromptShare = {
          id: '0192cf87-d4ab-7f2e-a8b1-c2d3e4f50902',
          publication_id: pubOwnedId,
          target_organization_id: orgA,
          target_name: 'Acme Org',
          created_by: 'user-1',
          created_at: '2026-12-27T09:00:00Z'
        };
        shares.push(added);
        return added;
      },
      'DELETE /api/v1/prompts/*/shares/*': (_request, params) => {
        revokedId = params[1] ?? '';
        const idx = shares.findIndex((s) => s.id === revokedId);
        if (idx >= 0) shares.splice(idx, 1);
        return new Response(null, { status: 204 });
      }
    }),
    ['read', 'configure']
  );

  const onClose = vi.fn();
  const view = mountWithState(
    PromptShareDialog,
    {
      publication: ownedPrompt,
      projects: [
        { id: projectA, name: 'Support' },
        { id: projectB, name: 'Payments' }
      ],
      organizations: [{ id: orgA, name: 'Acme Org' }],
      onClose
    },
    { attach: true }
  );

  await eventually(() => {
    expect(document.body.textContent).toContain('Payments');
  });

  const dialog = document.querySelector('dialog[open]') as HTMLElement;
  expect(dialog).not.toBeNull();

  // Revoke existing share
  const revokeBtn = findButton(dialog, 'Revoke Payments') ?? findButton(dialog, 'Revoke');
  expect(revokeBtn).not.toBeNull();
  revokeBtn!.click();
  flushSync();

  await eventually(() => {
    expect(revokedId).toBe('0192cf87-d4ab-7f2e-a8b1-c2d3e4f50901');
  });

  // Switch share target to Organization and grant share
  const select = dialog.querySelector('select') as HTMLSelectElement;
  expect(select).not.toBeNull();
  setFieldValue(select, 'organization');
  flushSync();

  // Pick organization in EntityPicker (open listbox or select option)
  const pickerInput = dialog.querySelector('input[role="combobox"]') as HTMLInputElement | null;
  if (pickerInput) {
    pickerInput.focus();
    pickerInput.click();
    flushSync();
    await eventually(() => {
      const option = Array.from(document.querySelectorAll('[role="option"]')).find((el) =>
        el.textContent?.includes('Acme Org')
      ) as HTMLElement | undefined;
      expect(option).toBeDefined();
      option!.click();
    });
  }

  clickButton(dialog, 'Grant read-only share');
  await eventually(() => {
    expect(createdBody).toEqual({ target_organization_id: orgA });
    expect(document.body.textContent).toContain('Acme Org');
  });

  view.unmount();
});

it('closes an untouched fork dialog without asking to discard the suggested name', async () => {
  serve(routes({}), ['read', 'configure']);
  const onClose = vi.fn();
  const { target } = mountWithState(
    PromptForkDialog,
    {
      publication: sharedPrompt,
      managedProjects: [{ id: projectA, name: 'Support' }],
      collections: [],
      onForked: () => {},
      onClose
    },
    { attach: true }
  );
  await eventually(() => expect(findControl(target, 'Prompt name').value).toBe('Global System Guard (fork)'));

  clickButton(target, 'Cancel');

  await eventually(() => expect(onClose).toHaveBeenCalled());
});
