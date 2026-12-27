import { flushSync } from 'svelte';
import { expect, it, onTestFinished, vi } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import GuardrailAttachments from './GuardrailAttachments.svelte';
import type { Policy } from './api.js';
import type { components } from '#lib/management/schema.js';

type Attachment = components['schemas']['GuardrailAttachment'];

const projectId = '00000000-0000-4000-8000-000000000011';
const routeId = '00000000-0000-4000-8000-000000000022';
const keyId = '00000000-0000-4000-8000-000000000033';

const policies = [
  { id: 'pol-1', policy_id: 'pol-1', name: 'PII Redaction', revision: 3, revision_id: 'pol-rev-3', etag: 'etag-1' }
] as unknown as Policy[];

const attachments = [
  {
    id: 'att-1',
    etag: 'att-etag-1',
    scope: 'project',
    scope_id: projectId,
    policy_id: 'pol-1',
    policy_revision_id: 'pol-rev-3',
    order: 0
  }
] as unknown as Attachment[];

function serveGuardrailEntities(operations: Parameters<typeof serve>[1]) {
  serve((request) => {
    const path = new URL(request.url).pathname;
    if (path === '/api/v1/project-memberships') {
      return json({ items: [{ id: projectId, name: 'Customer Support', role: 'manager' }] });
    }
    if (path === '/api/v1/routes') {
      return json({
        items: [
          { id: routeId, slug: 'support-chat', project_id: projectId, latest_revision: { id: 'r1', revision: 1 } }
        ]
      });
    }
    if (path === '/api/v1/api-keys') {
      return json({ items: [{ id: keyId, name: 'billing-worker-prod', project_id: projectId }] });
    }
    return json({ items: [] });
  }, operations);
}

it('swaps scope EntityPicker when scope changes and resolves attachment names with links', async () => {
  serveGuardrailEntities(['read', 'configure']);
  const { target } = mountWithState(
    GuardrailAttachments,
    { refresh: vi.fn(async () => {}), items: attachments, policies, canEdit: true, onChanged: vi.fn(async () => {}) },
    { attach: true }
  );

  // Resolved scope name + link and policy revision name in attachment list without inline UUID clutter in heading/subtitle
  await eventually(() => {
    const projectLink = [...target.querySelectorAll('a')].find((a) => a.textContent?.trim() === 'Customer Support');
    expect(projectLink?.getAttribute('href')).toContain(`projects/${projectId}`);
    expect(target.textContent).toContain('PII Redaction · Revision 3');
  });

  const heading = target.querySelector('.attachment-title h3');
  const subtitle = target.querySelector('.attachment-title p');
  expect(heading?.textContent).not.toContain(projectId);
  expect(subtitle?.textContent).not.toContain('pol-rev-3');

  const idsDetails = target.querySelector('details');
  expect(idsDetails?.open).toBe(false);
  expect(idsDetails?.querySelector('summary')?.textContent?.trim()).toBe('IDs');

  const copyScope = findButton(target, `Copy ID for scope ${projectId}`);
  const copyRevision = findButton(target, 'Copy ID for policy revision pol-rev-3');
  expect(copyScope).toBeDefined();
  expect(copyScope!.getAttribute('aria-label')).toBeNull();
  expect(copyRevision).toBeDefined();
  expect(copyRevision!.getAttribute('aria-label')).toBeNull();

  // Switch scope from project to route -> picker swaps to Route
  const scopeSelect = findControl(target, 'Scope', HTMLSelectElement);
  setFieldValue(scopeSelect, 'route', 'change');
  flushSync();

  const routeInput = await eventually(() => {
    const found = findControl(target, 'Route');
    expect(found.getAttribute('role')).toBe('combobox');
    expect(found.getAttribute('aria-busy')).toBeNull();
    return found;
  });

  setFieldValue(routeInput, 'support');
  await eventually(() => expect(target.querySelector('[role="option"]')?.textContent).toContain('support-chat'));
});

it('falls back to raw scope IDs when list permissions are absent', async () => {
  serveGuardrailEntities([]);
  const { target } = mountWithState(
    GuardrailAttachments,
    { refresh: vi.fn(async () => {}), items: attachments, policies, canEdit: true, onChanged: vi.fn(async () => {}) },
    { attach: true }
  );

  await eventually(() => {
    expect(target.querySelector('.attachment-title h3')?.textContent?.trim()).toBe('Project');
    expect(target.textContent).not.toContain('Restricted');
    expect(target.textContent).toContain(projectId);
    const scopeInput = findControl(target, 'Project');
    expect(scopeInput.classList.contains('mono')).toBe(true);
    expect(scopeInput.getAttribute('role')).toBeNull();
  });
});

it('resolves older pinned policy revisions by policy ID and uses neutral fallbacks when unmatched', async () => {
  serveGuardrailEntities(['read']);
  const pinnedAndUnknown = [
    {
      id: 'att-pinned',
      etag: 'att-etag-pinned',
      scope: 'installation',
      scope_id: 'installation',
      policy_id: 'pol-1',
      policy_revision_id: 'pol-rev-1',
      order: 0
    },
    {
      id: 'att-unknown',
      etag: 'att-etag-unknown',
      scope: 'project',
      scope_id: projectId,
      policy_id: 'pol-missing',
      policy_revision_id: 'pol-rev-missing',
      order: 1
    }
  ] as unknown as Attachment[];

  const { target } = mountWithState(
    GuardrailAttachments,
    {
      refresh: vi.fn(async () => {}),
      items: pinnedAndUnknown,
      policies,
      canEdit: false,
      onChanged: vi.fn(async () => {})
    },
    { attach: true }
  );

  await eventually(() => {
    const cards = [...target.querySelectorAll('.stack-card')];
    expect(cards).toHaveLength(2);
    expect(cards[0].querySelector('.attachment-title h3')?.textContent?.trim()).toBe('Installation');
    expect(cards[0].querySelector('.attachment-title p')?.textContent?.replace(/\s+/g, ' ').trim()).toBe(
      'Position 0 · PII Redaction · Pinned revision'
    );
    expect(cards[1].querySelector('.attachment-title p')?.textContent?.replace(/\s+/g, ' ').trim()).toBe(
      'Position 1 · Policy revision'
    );
  });

  expect(target.textContent).not.toContain('Restricted');
  expect(target.textContent).toContain('pol-rev-1');
  expect(target.textContent).toContain('pol-rev-missing');
});

it('shows a loading state while scope entities load and falls back neutrally for targets beyond page 1', async () => {
  const routesDeferred = Promise.withResolvers<Response>();
  onTestFinished(() => routesDeferred.resolve(json({ items: [] })));
  const page2RouteId = '00000000-0000-4000-8000-000000000099';

  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/routes') return routesDeferred.promise;
      return json({ items: [] });
    },
    ['read']
  );

  const { target } = mountWithState(
    GuardrailAttachments,
    {
      refresh: vi.fn(async () => {}),
      items: [
        {
          id: 'att-route',
          etag: 'att-etag-route',
          scope: 'route',
          scope_id: page2RouteId,
          policy_id: 'pol-1',
          policy_revision_id: 'pol-rev-3',
          order: 0
        } as unknown as Attachment
      ],
      policies,
      canEdit: false,
      onChanged: vi.fn(async () => {})
    },
    { attach: true }
  );

  await eventually(() => {
    expect(target.querySelector('.attachment-title h3')?.textContent?.replace(/\s+/g, ' ').trim()).toBe(
      'Route · Loading…'
    );
  });
  expect(target.textContent).not.toContain('Restricted');

  routesDeferred.resolve(
    json({
      items: [{ id: routeId, slug: 'support-chat', project_id: projectId, latest_revision: { id: 'r1', revision: 1 } }],
      next_cursor: 'page-2'
    })
  );

  await eventually(() => {
    expect(target.querySelector('.attachment-title h3')?.textContent?.trim()).toBe('Route');
  });
  expect(target.textContent).not.toContain('Restricted');
  expect(target.textContent).toContain(page2RouteId);
});
