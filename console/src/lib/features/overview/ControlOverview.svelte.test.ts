import { describe, expect, it } from 'vitest';
import { authLifecycle } from '#lib/session/lifecycle.js';
import { mountWithState } from '#test/mount.js';
import ControlOverview from './ControlOverview.svelte';

describe('ControlOverview', () => {
  it('hides installation-scoped settings and audit cards for assigned-scope users', () => {
    authLifecycle.establishSession({
      user: {
        id: 'member',
        email: 'member@example.test',
        display_name: 'Member',
        role: 'developer',
        access_scope: 'assigned',
        operations: ['read', 'usage', 'keys', 'self']
      },
      csrf_token: 'fixture-csrf'
    });
    const { target } = mountWithState(ControlOverview);

    expect(target.textContent).toContain('API keys');
    expect(target.textContent).toContain('Your profile');
    expect(target.textContent).not.toContain('Installation settings');
    expect(target.textContent).not.toContain('Audit log');
    expect(target.textContent).not.toContain('Members');
  });

  it('shows settings and audit cards for global-scope users', () => {
    authLifecycle.establishSession({
      user: {
        id: 'owner',
        email: 'owner@example.test',
        display_name: 'Owner',
        role: 'owner',
        access_scope: 'global',
        operations: ['read', 'access_read', 'self']
      },
      csrf_token: 'fixture-csrf'
    });
    const { target } = mountWithState(ControlOverview);

    expect(target.textContent).toContain('Members');
    expect(target.textContent).toContain('Installation settings');
    expect(target.textContent).toContain('Audit log');
  });
});
