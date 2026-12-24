import { flushSync } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import { createQuery } from '@tanstack/svelte-query';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, mountWithState, setFieldValue } from '#test/mount.js';
import DelegationsPage from '#lib/features/agents/activity/DelegationsPage.svelte';
import ExposurePage from '#lib/features/agents/activity/ExposurePage.svelte';
import RunDetailPage from '#lib/features/agents/activity/RunDetailPage.svelte';
import RunsPage from '#lib/features/agents/activity/RunsPage.svelte';
import TaskDetailPage from '#lib/features/agents/activity/TaskDetailPage.svelte';
import ToolCallsPage from '#lib/features/agents/activity/ToolCallsPage.svelte';
import AgentAuthorizationForm from '#lib/features/agents/grants/AgentAuthorizationForm.svelte';
import { initialState } from '#lib/features/agents/grants/grantsState.js';
import InvestigationDetailPage from '#lib/features/agents/investigations/InvestigationDetailPage.svelte';

vi.mock('$app/state', () => ({ page: { url: new URL('http://localhost/activity') } }));

const at = '2026-01-01T00:00:00Z';
const projectID = '11111111-1111-4111-8111-111111111111';
const missingProjectID = '99999999-9999-4999-8999-999999999999';
const apiKeyID = '22222222-2222-4222-8222-222222222222';
const missingApiKeyID = '88888888-8888-4888-8888-888888888888';

const lookupRoutes = {
  'GET /api/v1/project-memberships': { items: [{ id: projectID, name: 'Payments Core', role: 'manager' }] },
  'GET /api/v1/api-keys': {
    items: [{ id: apiKeyID, name: 'Ops Triage Key', project_id: projectID, project_name: 'Payments Core' }]
  }
};

const amounts = { observed_cost: '0', observed_charge: '0', remaining_cost: '0', remaining_charge: '0' };

describe('agent views entity name resolution', () => {
  it('resolves project and API key names on RunDetailPage and falls back to raw UUIDs when missing or unauthorized', async () => {
    serve(
      routes({
        ...lookupRoutes,
        'GET /api/v1/agent-runs/run-1': {
          id: 'run-1',
          project_id: projectID,
          api_key_id: apiKeyID,
          created_at: at,
          steps: [],
          approvals: []
        },
        'GET /api/v1/agent-runs/run-1/spans': { items: [] }
      }),
      ['read']
    );
    const { target } = mountWithState(RunDetailPage, { runID: 'run-1' });
    await eventually(() => {
      expect(target.textContent).toContain('Payments Core');
      expect(target.textContent).toContain('Ops Triage Key');
    });
    expect(target.querySelector(`.entity-name[title="${projectID}"] .entity-name-id`)?.textContent).toBe(projectID);
    expect(target.querySelector(`.entity-name[title="${apiKeyID}"] .entity-name-id`)?.textContent).toBe(apiKeyID);

    // Missing entity fallback
    serve(
      routes({
        ...lookupRoutes,
        'GET /api/v1/agent-runs/run-missing': {
          id: 'run-missing',
          project_id: missingProjectID,
          api_key_id: missingApiKeyID,
          created_at: at,
          steps: [],
          approvals: []
        },
        'GET /api/v1/agent-runs/run-missing/spans': { items: [] }
      }),
      ['read']
    );
    const missing = mountWithState(RunDetailPage, { runID: 'run-missing' });
    await eventually(() => {
      expect(missing.target.textContent).toContain(missingProjectID);
      expect(missing.target.textContent).toContain(missingApiKeyID);
    });
    expect(missing.target.querySelectorAll('code.entity-name-fallback')).toHaveLength(2);

    // Permission-disabled fallback does not call list endpoints
    const seenPaths: string[] = [];
    serve((request) => {
      const path = new URL(request.url).pathname;
      seenPaths.push(path);
      if (path === '/api/v1/agent-runs/run-denied') {
        return json({
          id: 'run-denied',
          project_id: projectID,
          api_key_id: apiKeyID,
          created_at: at,
          steps: [],
          approvals: []
        });
      }
      return json({ items: [] });
    }, []);
    const denied = mountWithState(RunDetailPage, { runID: 'run-denied' });
    await eventually(() => expect(denied.target.textContent).toContain(projectID));
    expect(seenPaths).not.toContain('/api/v1/project-memberships');
    expect(seenPaths).not.toContain('/api/v1/api-keys');
  });

  it('resolves project and API key names on TaskDetailPage and ToolCallsPage', async () => {
    serve(
      routes({
        ...lookupRoutes,
        'GET /api/v1/a2a-tasks/task-1': {
          id: 'task-1',
          state: 'completed',
          callback_attempts: 0,
          project_id: projectID,
          api_key_id: apiKeyID,
          publication_id: 'pub-1',
          revision_id: 'rev-1',
          created_at: at,
          deadline_at: at,
          remote_fees: [],
          callback_models: [],
          callback_tools: []
        },
        'GET /api/v1/mcp-tool-calls': {
          items: [
            {
              id: 'call-1',
              dispatch_id: 'disp-1',
              tool_alias: 'search',
              project_id: projectID,
              api_key_id: apiKeyID,
              toolset_revision_id: 'ts-rev',
              server_revision_id: 'srv-rev',
              input_digest: 'sha256:abc',
              status: 'succeeded',
              debit_state: 'settled',
              pricing_state: 'priced',
              ...amounts,
              identity_decisions: [],
              guardrail_decisions: [],
              started_at: at
            }
          ]
        }
      }),
      ['read']
    );

    const taskView = mountWithState(TaskDetailPage, { taskID: 'task-1' });
    await eventually(() => {
      expect(taskView.target.textContent).toContain('Payments Core');
      expect(taskView.target.textContent).toContain('Ops Triage Key');
    });

    const callsView = mountWithState(ToolCallsPage);
    await eventually(() => {
      expect(callsView.target.textContent).toContain('Payments Core');
      expect(callsView.target.textContent).toContain('Ops Triage Key');
    });
  });

  it('resolves API key and project names across RunsPage, DelegationsPage, and ExposurePage', async () => {
    serve(
      routes({
        ...lookupRoutes,
        'GET /api/v1/agent-runs': {
          items: [{ id: 'run-1', project_id: projectID, api_key_id: apiKeyID, created_at: at }]
        },
        'GET /api/v1/agent-delegations': {
          items: [
            {
              id: 'del-1',
              project_id: projectID,
              api_key_id: apiKeyID,
              agent_id: 'agent-1',
              budget: { daily: { accrued: '0' }, monthly: { accrued: '0' } },
              expires_at: at
            }
          ]
        },
        'GET /api/v1/execution-debits': {
          items: [
            {
              id: 'debit-1',
              api_key_id: apiKeyID,
              state: 'provisional',
              currency: 'USD',
              ...amounts,
              bound_violation: false
            }
          ]
        }
      }),
      ['read']
    );

    const runs = mountWithState(RunsPage);
    await eventually(() => {
      expect(runs.target.textContent).toContain('Payments Core');
      expect(runs.target.textContent).toContain('Ops Triage Key');
    });

    const delegations = mountWithState(DelegationsPage);
    await eventually(() => {
      expect(delegations.target.textContent).toContain('Payments Core');
      expect(delegations.target.textContent).toContain('Ops Triage Key');
    });

    const exposure = mountWithState(ExposurePage);
    await eventually(() => {
      expect(exposure.target.textContent).toContain('Ops Triage Key');
    });
  });

  it('resolves project name on InvestigationDetailPage and respects missing permissions', async () => {
    serve(
      routes({
        ...lookupRoutes,
        'GET /api/v1/investigations/inv-1': {
          id: 'inv-1',
          project_id: projectID,
          created_at: at,
          summary: 'Latency spike investigation',
          filters: {},
          evidence: []
        }
      }),
      ['read']
    );

    const view = mountWithState(InvestigationDetailPage, { investigationID: 'inv-1' });
    await eventually(() => expect(view.target.textContent).toContain('Payments Core'));
    expect(view.target.querySelector(`.entity-name[title="${projectID}"] .entity-name-id`)?.textContent).toBe(
      projectID
    );

    const seenPaths: string[] = [];
    serve((request) => {
      const path = new URL(request.url).pathname;
      seenPaths.push(path);
      return json({
        id: 'inv-denied',
        project_id: projectID,
        created_at: at,
        summary: 'Denied lookup',
        filters: {},
        evidence: []
      });
    }, []);
    const denied = mountWithState(InvestigationDetailPage, { investigationID: 'inv-denied' });
    await eventually(() => expect(denied.target.textContent).toContain(projectID));
    expect(seenPaths).not.toContain('/api/v1/project-memberships');
  });

  it('lets operators search and pick an API key by name or paste an ID in AgentAuthorizationForm', async () => {
    serve(routes(lookupRoutes), ['read']);
    const patch = vi.fn();
    const startAgentEnrollment = vi.fn(async () => undefined);
    const enrollment = { clearInvitation: vi.fn() };
    const agents = {
      data: [{ id: 'agent-1', name: 'Support Agent', revision_id: 'rev-1', retired: false }],
      isPending: false,
      isError: false,
      error: null
    } as unknown as ReturnType<typeof createQuery>;

    const { target } = mountWithState(
      AgentAuthorizationForm,
      {
        pageState: { ...initialState(), agentID: 'agent-1' },
        agents: agents as never,
        working: false,
        patch,
        enrollment: enrollment as never,
        startAgentEnrollment
      },
      { attach: true }
    );

    const input = await eventually(() => {
      const found = target.querySelector<HTMLInputElement>('input[role="combobox"]');
      expect(found).not.toBeNull();
      expect(found?.getAttribute('aria-busy')).toBeNull();
      return found!;
    });

    setFieldValue(input, 'Ops Triage');
    await eventually(() => {
      const options = target.querySelectorAll('[role="option"]');
      expect(options).toHaveLength(1);
      expect(options[0].textContent).toContain('Ops Triage Key');
    });

    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }));
    flushSync();
    expect(patch).toHaveBeenLastCalledWith({ agentKeyID: apiKeyID });

    // Built-in manual ID paste fallback
    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true, cancelable: true }));
    flushSync();
    clickButton(target, 'Paste an ID instead');
    flushSync();
    const manualInput = target.querySelector<HTMLInputElement>('input.mono');
    expect(manualInput).not.toBeNull();
    setFieldValue(manualInput!, missingApiKeyID);
    expect(patch).toHaveBeenLastCalledWith({ agentKeyID: missingApiKeyID });

    // Permission-disabled role falls back to manual input without calling /api/v1/api-keys
    const seenPaths: string[] = [];
    serve((request) => {
      seenPaths.push(new URL(request.url).pathname);
      return json({ items: [] });
    }, []);
    const denied = mountWithState(
      AgentAuthorizationForm,
      {
        pageState: { ...initialState(), agentID: 'agent-1' },
        agents: agents as never,
        working: false,
        patch,
        enrollment: enrollment as never,
        startAgentEnrollment
      },
      { attach: true }
    );
    await eventually(() => expect(denied.target.querySelector('input.mono')).not.toBeNull());
    expect(seenPaths).not.toContain('/api/v1/api-keys');
  });
});
