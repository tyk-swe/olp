import { describe, expect, it, vi } from 'vitest';
import type { useMutation } from '#lib/editing/action.svelte.js';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { mountWithState } from '#test/mount.js';
import type { components } from '#lib/management/schema.js';
import type { CapturePolicyField } from './capturePolicyDraft.js';
import CapturePolicyDialog from './CapturePolicyDialog.svelte';

const projectA = '11111111-1111-4111-8111-111111111111';
const projectB = '22222222-2222-4222-8222-222222222222';

const redactors: components['schemas']['GuardrailResponse'][] = [
  {
    id: 'det-1',
    name: 'prod-pii',
    project_id: projectA,
    type: 'builtin.pii',
    configuration: {},
    timeout_ms: 1000,
    on_error: 'fail_closed',
    revision: 1,
    revision_id: 'rev-1',
    active_revision_id: 'rev-1',
    retired_at: null,
    etag: 'etag-1'
  },
  {
    id: 'det-2',
    name: 'unmapped-secrets',
    project_id: projectB,
    type: 'builtin.secrets',
    configuration: {},
    timeout_ms: 1000,
    on_error: 'fail_closed',
    revision: 1,
    revision_id: 'rev-2',
    active_revision_id: 'rev-2',
    retired_at: null,
    etag: 'etag-2'
  }
];

describe('CapturePolicyDialog redactor suggestions', () => {
  it('formats redactor datalist options with plain guardrail type labels and resolved project names without raw UUIDs', async () => {
    serve(
      routes({
        'GET /api/v1/project-memberships': { items: [{ id: projectA, name: 'Atlas', role: 'manager' }] },
        'GET /api/v1/routes': { items: [] },
        'GET /api/v1/api-keys': { items: [] }
      }),
      ['read', 'settings']
    );

    const action = {
      busy: false,
      error: null,
      fieldErrors: {},
      check: vi.fn(),
      run: vi.fn(),
      submit: vi.fn(),
      reset: vi.fn(),
      dismiss: vi.fn()
    } as unknown as ReturnType<typeof useMutation<CapturePolicyField>>;
    const { target } = mountWithState(CapturePolicyDialog, {
      action,
      editingPolicy: null,
      canManageInstallation: true,
      sinkOptions: [{ export_sink_id: 'sink-1', name: 'Warehouse', type: 'https' }],
      redactors,
      canMutate: () => true,
      onClose: vi.fn(),
      saved: vi.fn()
    });

    await eventually(() => {
      const options = [...target.querySelectorAll('#capture-redactor-options option')];
      expect(options).toHaveLength(2);
      expect(options[0].textContent?.trim()).toBe('PII detection · Atlas');
    });

    const options = [...target.querySelectorAll('#capture-redactor-options option')];
    expect(options[0].getAttribute('value')).toBe('prod-pii');
    expect(options[1].getAttribute('value')).toBe('unmapped-secrets');
    expect(options[1].textContent?.trim()).toBe('Secrets detection');

    const datalistText = target.querySelector('#capture-redactor-options')?.textContent ?? '';
    expect(datalistText).not.toContain(projectA);
    expect(datalistText).not.toContain(projectB);
    expect(datalistText).not.toContain('builtin.pii');
    expect(datalistText).not.toContain('builtin.secrets');
  });
});
