import { expect, it, vi } from 'vitest';
import { authLifecycle } from '#lib/session/lifecycle.js';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { mountWithState } from '#test/mount.js';
import InvestigationNewPage from './InvestigationNewPage.svelte';

vi.mock('$app/state', () => ({ page: { url: new URL('http://localhost/activity') } }));

it('only offers writable projects to an assigned operator', async () => {
  serve(
    routes({
      'GET /api/v1/project-memberships': {
        items: [
          { id: 'writable', name: 'Writable project', role: 'manager' },
          { id: 'read-only', name: 'Read-only project', role: 'viewer' }
        ]
      }
    }),
    ['read', 'configure']
  );
  authLifecycle.establishSession({
    csrf_token: 'fixture-csrf',
    user: {
      id: 'operator',
      display_name: 'Operator',
      email: 'operator@example.test',
      access_scope: 'assigned',
      role: 'operator',
      operations: ['read', 'configure']
    }
  });
  const { target } = mountWithState(InvestigationNewPage);
  await eventually(() => expect(target.querySelector('option[value="writable"]')).not.toBeNull());
  expect(target.querySelector('option[value="read-only"]')).toBeNull();
});
