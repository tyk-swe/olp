import { describe, expect, it, vi } from 'vitest';
import type { useMutation } from '#lib/editing/action.svelte.js';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { mountWithState } from '#test/mount.js';
import type { components } from '#lib/management/schema.js';
import type { CapturePolicyField } from './capturePolicyDraft.js';
import CapturePolicyDialog from './CapturePolicyDialog.svelte';
import { capturePolicy } from './test/fixtures';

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

  it('formats sink choices with human-readable type labels and hides pinned redactor revision UUIDs behind a popover', async () => {
    const revisionId = 'rev-uuid-0000-4000-8000-000000000077';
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
      editingPolicy: capturePolicy({
        sink: 'sink-otlp',
        redact: ['prod-pii'],
        redactor_revisions: [
          { name: 'prod-pii', guardrail_id: 'det-1', type: 'builtin.pii', revision: 2, revision_id: revisionId }
        ]
      }),
      canManageInstallation: true,
      sinkOptions: [
        { export_sink_id: 'sink-otlp', name: 'Langfuse', type: 'otlp_logs' },
        { export_sink_id: 'sink-azure', name: 'Archive', type: 'azure_blob' }
      ],
      redactors,
      canMutate: () => true,
      onClose: vi.fn(),
      saved: vi.fn()
    });

    const sinkOptionLabels = [...target.querySelectorAll('select option')].map((el) => el.textContent?.trim());
    expect(sinkOptionLabels).toContain('Langfuse (OTLP logs)');
    expect(sinkOptionLabels).toContain('Archive (Azure Blob)');
    expect(sinkOptionLabels.join(' ')).not.toContain('otlp_logs');
    expect(sinkOptionLabels.join(' ')).not.toContain('azure_blob');

    const pinnedList = target.querySelector('ul[aria-label="Pinned redactor revisions"]')!;
    expect(pinnedList.textContent).toContain('prod-pii · revision 2');
    expect(pinnedList.textContent).not.toContain(revisionId);

    const popoverTrigger = pinnedList.querySelector<HTMLButtonElement>('button.info-popover-trigger')!;
    popoverTrigger.click();
    await eventually(() => expect(pinnedList.textContent).toContain(revisionId));
  });
});
