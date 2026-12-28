import { expect, it, onTestFinished, vi } from 'vitest';
import { flushSync } from 'svelte';
import { json, problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState, setFieldValue } from '#test/mount.js';
import { HEALTH_POLL_INTERVAL, type ProviderHealth } from '#lib/features/health/api.js';
import HealthPage from './HealthPage.svelte';

const PROVIDER_IN_USE_TYPE = 'https://openllmproxy.dev/problems/configuration_resource_in_use';

function providerItem(overrides: Partial<ProviderHealth> = {}): ProviderHealth {
  return {
    provider_id: 'prov-openai',
    provider_name: 'OpenAI Production',
    provider_kind: 'openai',
    provider_state: 'active',
    status: 'degraded',
    attempt_count: 100,
    success_count: 74,
    rate_limit_count: 19,
    server_error_count: 14,
    transport_error_count: 3,
    average_latency_ms: 1840,
    last_attempt_at: '2026-12-23T10:40:00Z',
    last_probe_at: '2026-12-23T10:39:00Z',
    last_probe_status: 'failed',
    last_probe_detail: 'HTTP 503 upstream overloaded',
    circuit_open_until: null,
    active_probe: null,
    ...overrides
  };
}

function providerDetail(id: string, name: string, etag: string, state: 'active' | 'disabled' = 'active') {
  return {
    id,
    name,
    etag,
    state,
    active_revision: state === 'active' ? 1 : null,
    pending_activation: false,
    connector_ready: true,
    enabled_model_count: 1,
    configuration: { kind: 'openai' },
    created_at: '2026-12-01T00:00:00Z',
    updated_at: '2026-12-23T10:00:00Z'
  };
}

function readyPayload() {
  return {
    status: 'healthy',
    generation: 1,
    asynchronous_plane: 'healthy',
    asynchronous_plane_current: true,
    asynchronous_plane_drained: true,
    worker_tasks_stale: 0,
    worker_tasks_unknown: 0,
    media_reconciliation_pending: 0,
    request_metadata_gateway_unresolved_epochs: 0,
    request_metadata_consumer_pending_events: 0
  };
}

function findCard(target: ParentNode, providerName: string): HTMLElement {
  const card = [...target.querySelectorAll<HTMLElement>('article.provider-card')].find((article) =>
    article.querySelector('h3')?.textContent?.includes(providerName)
  );
  if (!card) throw new Error(`Missing provider card for ${providerName}`);
  return card;
}

function probeReply(providerId: string, succeeded: boolean, detail: string, etag: string) {
  return new Response(
    JSON.stringify({
      provider_id: providerId,
      succeeded,
      checked_at: '2026-12-23T10:45:00Z',
      probe_type: 'models',
      detail,
      discovered_models: succeeded ? 4 : null
    }),
    { status: 200, headers: { 'Content-Type': 'application/json', ETag: etag } }
  );
}

it('renders provider and filtered request links while hiding mutating controls for read-only principals', async () => {
  serve(
    routes({
      'GET /api/v1/health/ready': readyPayload(),
      'GET /api/v1/provider-health': {
        window_minutes: 15,
        items: [
          providerItem({ provider_id: 'prov-1', provider_name: 'OpenAI Production', status: 'degraded' }),
          providerItem({
            provider_id: 'prov-2',
            provider_name: 'Azure East',
            provider_kind: 'azure_openai',
            provider_state: 'disabled',
            status: 'disabled'
          })
        ]
      }
    }),
    ['read']
  );

  const { target } = mountWithState(HealthPage, undefined, { attach: true });

  await eventually(() => expect(target.querySelectorAll('article.provider-card')).toHaveLength(2));

  const openaiCard = findCard(target, 'OpenAI Production');
  const nameLink = openaiCard.querySelector<HTMLAnchorElement>('h3 a');
  expect(nameLink?.getAttribute('href')).toContain('providers/prov-1');

  const requestsLink = [...openaiCard.querySelectorAll<HTMLAnchorElement>('a')].find(
    (link) => link.textContent?.trim() === 'View requests'
  );
  expect(requestsLink).toBeDefined();
  const requestsHref = requestsLink?.getAttribute('href') ?? '';
  expect(requestsHref).toContain('requests?');
  const params = new URLSearchParams(requestsHref.split('?')[1]);
  expect(params.get('provider_id')).toBe('prov-1');
  expect(params.get('started_after')).toMatch(/^\d{4}-\d{2}-\d{2}T.*Z$/);

  expect(findButton(target, 'Test degraded')).toBeUndefined();
  expect(findButton(openaiCard, 'Test connection')).toBeUndefined();
  expect(findButton(openaiCard, 'Disable')).toBeUndefined();

  const azureCard = findCard(target, 'Azure East');
  expect(findButton(azureCard, 'Reactivate')).toBeUndefined();
});

it('probes a provider with its fetched ETag, displays inline probe feedback, and refreshes health', async () => {
  let healthCalls = 0;
  let probeIfMatch: string | null = null;

  serve(
    routes({
      'GET /api/v1/health/ready': readyPayload(),
      'GET /api/v1/provider-health': () => {
        healthCalls += 1;
        return {
          window_minutes: 15,
          items: [
            providerItem({ provider_id: 'prov-ok', provider_name: 'Anthropic Primary', status: 'healthy' }),
            providerItem({ provider_id: 'prov-bad', provider_name: 'OpenAI Production', status: 'degraded' })
          ]
        };
      },
      'GET /api/v1/providers/*': (_req, [id]) => providerDetail(id, id, `etag-${id}`),
      'POST /api/v1/providers/*/probe': (req, [id]) => {
        probeIfMatch = req.headers.get('If-Match');
        if (id === 'prov-bad') {
          return probeReply(id, false, 'HTTP 503 upstream overloaded', `etag-${id}-2`);
        }
        return probeReply(id, true, 'Upstream reachable', `etag-${id}-2`);
      }
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(HealthPage, undefined, { attach: true });
  await eventually(() => expect(target.querySelectorAll('article.provider-card')).toHaveLength(2));
  const initialHealthCalls = healthCalls;

  const degradedCard = findCard(target, 'OpenAI Production');
  clickButton(degradedCard, 'Test connection');

  await eventually(() => {
    const alert = degradedCard.querySelector('[role="alert"]');
    expect(alert?.textContent).toContain('Connection test failed: HTTP 503 upstream overloaded');
  });
  expect(probeIfMatch).toBe('"etag-prov-bad"');
  expect(healthCalls).toBeGreaterThan(initialHealthCalls);

  const healthyCard = findCard(target, 'Anthropic Primary');
  clickButton(healthyCard, 'Test connection');

  await eventually(() => {
    const status = healthyCard.querySelector('[role="status"]');
    expect(status?.textContent).toContain('Connection succeeded: Upstream reachable');
  });
});

it('confirms before disabling a provider and surfaces 409 conflict with a provider settings link', async () => {
  let disableCalls = 0;
  let disableIfMatch: string | null = null;
  let conflictMode = false;

  serve(
    routes({
      'GET /api/v1/health/ready': readyPayload(),
      'GET /api/v1/provider-health': {
        window_minutes: 15,
        items: [providerItem({ provider_id: 'prov-live', provider_name: 'OpenAI Production', status: 'degraded' })]
      },
      'GET /api/v1/providers/*': (_req, [id]) => providerDetail(id, 'OpenAI Production', 'etag-live'),
      'POST /api/v1/providers/*/disable': (req) => {
        disableCalls += 1;
        disableIfMatch = req.headers.get('If-Match');
        if (conflictMode) {
          return problem(409, 'Provider is still referenced by route default-chat.', PROVIDER_IN_USE_TYPE);
        }
        return json({ runtime_generation: { sequence: 12 } });
      }
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(HealthPage, undefined, { attach: true });
  await eventually(() => expect(target.querySelectorAll('article.provider-card')).toHaveLength(1));

  const card = findCard(target, 'OpenAI Production');

  // Cancel confirmation -> no disable API call
  clickButton(card, 'Disable');
  await eventually(() => expect(document.body.querySelector('dialog')).not.toBeNull());
  const dialog = document.body.querySelector('dialog')!;
  clickButton(dialog, 'Cancel');
  await eventually(() => expect(document.body.querySelector('dialog')).toBeNull());
  expect(disableCalls).toBe(0);

  // Confirm disable with 409 Conflict -> inline conflict + link to provider settings
  conflictMode = true;
  clickButton(card, 'Disable');
  await eventually(() => expect(document.body.querySelector('dialog')).not.toBeNull());
  clickButton(document.body.querySelector('dialog')!, 'Disable');

  await eventually(() => {
    const alert = card.querySelector('[role="alert"]');
    expect(alert?.textContent).toContain('Provider is still referenced by route default-chat.');
    const settingsLink = alert?.querySelector<HTMLAnchorElement>('a');
    expect(settingsLink?.getAttribute('href')).toContain('providers/prov-live');
  });
  expect(disableCalls).toBe(1);
  expect(disableIfMatch).toBe('"etag-live"');

  // Confirm disable succeeding -> inline success status
  conflictMode = false;
  clickButton(card, 'Disable');
  await eventually(() => expect(document.body.querySelector('dialog')).not.toBeNull());
  clickButton(document.body.querySelector('dialog')!, 'Disable');

  await eventually(() => {
    const status = card.querySelector('[role="status"]');
    expect(status?.textContent).toContain('Provider disabled.');
    expect(status?.textContent).not.toContain('runtime generation');
  });
  expect(disableCalls).toBe(2);
});

it('reactivates a disabled provider and bulk-tests only degraded or unhealthy providers', async () => {
  const probedIds: string[] = [];
  let activateCalls = 0;

  serve(
    routes({
      'GET /api/v1/health/ready': readyPayload(),
      'GET /api/v1/provider-health': {
        window_minutes: 15,
        items: [
          providerItem({ provider_id: 'prov-deg', provider_name: 'OpenAI Degraded', status: 'degraded' }),
          providerItem({ provider_id: 'prov-unavail', provider_name: 'Vertex Down', status: 'unavailable' }),
          providerItem({ provider_id: 'prov-ok', provider_name: 'Anthropic Healthy', status: 'healthy' }),
          providerItem({
            provider_id: 'prov-off',
            provider_name: 'Azure Disabled',
            provider_state: 'disabled',
            status: 'disabled'
          })
        ]
      },
      'GET /api/v1/providers/*': (_req, [id]) =>
        providerDetail(id, id, `etag-${id}`, id === 'prov-off' ? 'disabled' : 'active'),
      'POST /api/v1/providers/*/probe': (_req, [id]) => {
        probedIds.push(id);
        return probeReply(id, id === 'prov-deg', id === 'prov-deg' ? 'Recovered' : 'Still timing out', `etag-${id}-2`);
      },
      'POST /api/v1/providers/*/activate': () => {
        activateCalls += 1;
        return json({ runtime_generation: { sequence: 15 } });
      }
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(HealthPage, undefined, { attach: true });
  await eventually(() => expect(target.querySelectorAll('article.provider-card')).toHaveLength(4));

  // Test degraded probes only prov-deg and prov-unavail
  clickButton(target, 'Test degraded');
  await eventually(() => expect(probedIds.sort()).toEqual(['prov-deg', 'prov-unavail']));

  const degCard = findCard(target, 'OpenAI Degraded');
  const unavailCard = findCard(target, 'Vertex Down');
  const healthyCard = findCard(target, 'Anthropic Healthy');
  const disabledCard = findCard(target, 'Azure Disabled');

  await eventually(() => {
    expect(degCard.querySelector('[role="status"]')?.textContent).toContain('Connection succeeded: Recovered');
    expect(unavailCard.querySelector('[role="alert"]')?.textContent).toContain(
      'Connection test failed: Still timing out'
    );
  });
  expect(healthyCard.querySelector('[role="status"], [role="alert"]')).toBeNull();
  expect(disabledCard.querySelector('[role="status"], [role="alert"]')).toBeNull();

  // Reactivate disabled provider
  clickButton(disabledCard, 'Reactivate');
  flushSync();
  await eventually(() => {
    expect(activateCalls).toBe(1);
    const statusText = disabledCard.querySelector('[role="status"]')?.textContent ?? '';
    expect(statusText).toContain('Provider reactivated.');
    expect(statusText).not.toContain('runtime generation');
  });
});

it('preserves disable and reactivate confirmations when health refresh fails and clears the warning on Retry refresh', async () => {
  let failHealth = false;
  let healthCalls = 0;

  serve(
    routes({
      'GET /api/v1/health/ready': readyPayload(),
      'GET /api/v1/provider-health': () => {
        healthCalls += 1;
        if (failHealth) {
          return problem(503, 'Health database temporarily unavailable.');
        }
        return {
          window_minutes: 15,
          items: [
            providerItem({ provider_id: 'prov-live', provider_name: 'OpenAI Production', status: 'degraded' }),
            providerItem({
              provider_id: 'prov-off',
              provider_name: 'Azure Disabled',
              provider_state: 'disabled',
              status: 'disabled'
            })
          ]
        };
      },
      'GET /api/v1/providers/*': (_req, [id]) =>
        providerDetail(id, id, `etag-${id}`, id === 'prov-off' ? 'disabled' : 'active'),
      'POST /api/v1/providers/*/disable': () => json({ runtime_generation: { sequence: 12 } }),
      'POST /api/v1/providers/*/activate': () => json({ runtime_generation: { sequence: 15 } })
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(HealthPage, undefined, { attach: true });
  await eventually(() => expect(target.querySelectorAll('article.provider-card')).toHaveLength(2));

  // Disable succeeds while follow-up health refresh fails
  failHealth = true;
  const liveCard = findCard(target, 'OpenAI Production');
  clickButton(liveCard, 'Disable');
  await eventually(() => expect(document.body.querySelector('dialog')).not.toBeNull());
  clickButton(document.body.querySelector('dialog')!, 'Disable');

  await eventually(() => {
    const status = liveCard.querySelector('[role="status"]');
    expect(status?.textContent).toContain('Provider disabled.');
    expect(status?.textContent).toContain('Displayed health data may be stale:');
    expect(status?.textContent).toContain('Health database temporarily unavailable.');
    expect(status?.textContent).not.toContain('Could not disable this provider.');
    expect(status?.textContent).not.toContain('runtime generation');
    expect(findButton(liveCard, 'Retry refresh')).toBeDefined();
  });
  expect(liveCard.querySelector('[role="alert"]')).toBeNull();

  // Retry refresh succeeds and clears the stale warning while keeping the confirmation
  failHealth = false;
  const callsBeforeRetry = healthCalls;
  clickButton(liveCard, 'Retry refresh');

  await eventually(() => {
    expect(healthCalls).toBeGreaterThan(callsBeforeRetry);
    const status = liveCard.querySelector('[role="status"]');
    expect(status?.textContent).toContain('Provider disabled.');
    expect(status?.textContent).not.toContain('Displayed health data may be stale:');
    expect(findButton(liveCard, 'Retry refresh')).toBeUndefined();
  });

  // Reactivate succeeds while follow-up health refresh fails
  failHealth = true;
  const offCard = findCard(target, 'Azure Disabled');
  clickButton(offCard, 'Reactivate');

  await eventually(() => {
    const status = offCard.querySelector('[role="status"]');
    expect(status?.textContent).toContain('Provider reactivated.');
    expect(status?.textContent).toContain('Displayed health data may be stale:');
    expect(status?.textContent).not.toContain('Could not reactivate this provider.');
    expect(status?.textContent).not.toContain('runtime generation');
    expect(findButton(offCard, 'Retry refresh')).toBeDefined();
  });
  expect(offCard.querySelector('[role="alert"]')).toBeNull();

  // Retry refresh clears the warning on reactivated card
  failHealth = false;
  clickButton(offCard, 'Retry refresh');

  await eventually(() => {
    const status = offCard.querySelector('[role="status"]');
    expect(status?.textContent).toContain('Provider reactivated.');
    expect(status?.textContent).not.toContain('Displayed health data may be stale:');
    expect(findButton(offCard, 'Retry refresh')).toBeUndefined();
  });
});

it('keeps card buttons disabled until probe refresh settles for single and bulk probes and surfaces refresh errors without losing probe results', async () => {
  let probeCalls = 0;
  let releaseRefresh: ((response: Response) => void) | null = null;
  let deferNextHealth = false;

  const healthPayload = () => ({
    window_minutes: 15,
    items: [
      providerItem({ provider_id: 'prov-1', provider_name: 'OpenAI Primary', status: 'degraded' }),
      providerItem({ provider_id: 'prov-2', provider_name: 'Vertex Backup', status: 'unavailable' })
    ]
  });

  serve(
    routes({
      'GET /api/v1/health/ready': readyPayload(),
      'GET /api/v1/provider-health': () => {
        if (!deferNextHealth) return healthPayload();
        deferNextHealth = false;
        return new Promise<Response>((resolve) => {
          releaseRefresh = resolve;
        });
      },
      'GET /api/v1/providers/*': (_req, [id]) => providerDetail(id, id, `etag-${id}`),
      'POST /api/v1/providers/*/probe': (_req, [id]) => {
        probeCalls += 1;
        return probeReply(id, true, 'Upstream reachable', `etag-${id}-2`);
      }
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(HealthPage, undefined, { attach: true });
  await eventually(() => expect(target.querySelectorAll('article.provider-card')).toHaveLength(2));

  // Single testConnection holds busy lock across refreshProviderHealth
  const card1 = findCard(target, 'OpenAI Primary');
  deferNextHealth = true;
  clickButton(card1, 'Test connection');

  await eventually(() => {
    expect(card1.querySelector('[role="status"]')?.textContent).toContain('Connection succeeded: Upstream reachable');
    expect(releaseRefresh).not.toBeNull();
  });

  // Buttons must remain disabled while refreshProviderHealth is still in flight
  const busyProbeButton = findButton(card1, 'Testing…');
  const busyDisableButton = findButton(card1, 'Disable');
  expect(busyProbeButton?.disabled).toBe(true);
  expect(busyDisableButton?.disabled).toBe(true);
  busyProbeButton?.click();
  flushSync();
  expect(probeCalls).toBe(1);

  releaseRefresh!(json(healthPayload()));
  releaseRefresh = null;

  await eventually(() => {
    expect(findButton(card1, 'Test connection')?.disabled).toBe(false);
    expect(findButton(card1, 'Disable')?.disabled).toBe(false);
  });

  // Bulk testDegraded keeps both cards busy until trailing refresh finishes and surfaces refresh failure without discarding probe results
  const card2 = findCard(target, 'Vertex Backup');
  deferNextHealth = true;
  clickButton(target, 'Test degraded');

  await eventually(() => {
    expect(probeCalls).toBe(3);
    expect(releaseRefresh).not.toBeNull();
  });

  expect(findButton(card1, 'Testing…')?.disabled).toBe(true);
  expect(findButton(card2, 'Testing…')?.disabled).toBe(true);
  expect(findButton(card1, 'Disable')?.disabled).toBe(true);
  expect(findButton(card2, 'Disable')?.disabled).toBe(true);

  releaseRefresh!(problem(502, 'Gateway refresh timed out.'));
  releaseRefresh = null;

  await eventually(() => {
    expect(findButton(card1, 'Test connection')?.disabled).toBe(false);
    expect(findButton(card2, 'Test connection')?.disabled).toBe(false);
    expect(card1.querySelector('[role="status"]')?.textContent).toContain('Connection succeeded: Upstream reachable');
    expect(card1.querySelector('[role="status"]')?.textContent).toContain('Gateway refresh timed out.');
    expect(findButton(card1, 'Retry refresh')).toBeDefined();
    expect(card2.querySelector('[role="status"]')?.textContent).toContain('Connection succeeded: Upstream reachable');
    expect(card2.querySelector('[role="status"]')?.textContent).toContain('Gateway refresh timed out.');
    expect(findButton(card2, 'Retry refresh')).toBeDefined();
  });
});

it('supports dismissing individual card banners and clears all banners when the window changes', async () => {
  serve(
    routes({
      'GET /api/v1/health/ready': readyPayload(),
      'GET /api/v1/provider-health': (req) => {
        const url = new URL(req.url, 'http://localhost');
        const windowMinutes = Number(url.searchParams.get('window_minutes') ?? '15');
        return {
          window_minutes: windowMinutes,
          items: [
            providerItem({ provider_id: 'prov-a', provider_name: 'OpenAI Primary', status: 'degraded' }),
            providerItem({ provider_id: 'prov-b', provider_name: 'Anthropic Backup', status: 'degraded' })
          ]
        };
      },
      'GET /api/v1/providers/*': (_req, [id]) => providerDetail(id, id, `etag-${id}`),
      'POST /api/v1/providers/*/probe': (_req, [id]) => probeReply(id, true, 'Upstream reachable', `etag-${id}-2`)
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(HealthPage, undefined, { attach: true });
  await eventually(() => expect(target.querySelectorAll('article.provider-card')).toHaveLength(2));

  const cardA = findCard(target, 'OpenAI Primary');
  const cardB = findCard(target, 'Anthropic Backup');

  clickButton(target, 'Test degraded');
  await eventually(() => {
    expect(cardA.querySelector('[role="status"]')).not.toBeNull();
    expect(cardB.querySelector('[role="status"]')).not.toBeNull();
  });

  // Dismiss button includes provider context for screen readers and dismisses only that card
  const dismissA = findButton(cardA, 'Dismiss');
  expect(dismissA).toBeDefined();
  expect(dismissA?.textContent).toContain('OpenAI Primary');
  clickButton(cardA, 'Dismiss');

  expect(cardA.querySelector('[role="status"]')).toBeNull();
  expect(cardB.querySelector('[role="status"]')).not.toBeNull();

  // Changing the Window select clears remaining banners
  const windowSelect = target.querySelector<HTMLSelectElement>('select[aria-label="Window"]')!;
  setFieldValue(windowSelect, '60');

  await eventually(() => {
    expect(cardB.querySelector('[role="status"]')).toBeNull();
    expect(target.textContent?.replace(/\s+/g, ' ')).toContain('Last 60 minutes');
  });
});

it('clears superseded probe banners on newer live polls while preserving active 409 conflict alerts', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
  onTestFinished(() => {
    vi.useRealTimers();
  });

  let probeTimestamp = '2026-12-23T10:39:00Z';

  serve(
    routes({
      'GET /api/v1/health/ready': readyPayload(),
      'GET /api/v1/provider-health': () => ({
        window_minutes: 15,
        items: [
          providerItem({
            provider_id: 'prov-probe',
            provider_name: 'OpenAI Primary',
            status: 'degraded',
            last_probe_at: probeTimestamp
          }),
          providerItem({
            provider_id: 'prov-conflict',
            provider_name: 'Anthropic In Use',
            status: 'degraded',
            last_probe_at: probeTimestamp
          })
        ]
      }),
      'GET /api/v1/providers/*': (_req, [id]) => providerDetail(id, id, `etag-${id}`),
      'POST /api/v1/providers/*/probe': (_req, [id]) => probeReply(id, true, 'Upstream reachable', `etag-${id}-2`),
      'POST /api/v1/providers/*/disable': () =>
        problem(409, 'Provider is still referenced by route default-chat.', PROVIDER_IN_USE_TYPE)
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(HealthPage, undefined, { attach: true });
  await eventually(() => expect(target.querySelectorAll('article.provider-card')).toHaveLength(2));

  const probeCard = findCard(target, 'OpenAI Primary');
  const conflictCard = findCard(target, 'Anthropic In Use');

  // Probe returns checked_at = 2026-12-23T10:45:00Z
  clickButton(probeCard, 'Test connection');
  await eventually(() => {
    expect(probeCard.querySelector('[role="status"]')?.textContent).toContain(
      'Connection succeeded: Upstream reachable'
    );
  });

  // Trigger 409 conflict on second provider
  clickButton(conflictCard, 'Disable');
  await eventually(() => expect(document.body.querySelector('dialog')).not.toBeNull());
  clickButton(document.body.querySelector('dialog')!, 'Disable');
  await eventually(() => {
    const alert = conflictCard.querySelector('[role="alert"]');
    expect(alert?.textContent).toContain('Provider is still referenced by route default-chat.');
    expect(alert?.querySelector('a')?.getAttribute('href')).toContain('providers/prov-conflict');
  });

  // Poll returns a newer last_probe_at timestamp -> probe banner clears, conflict alert remains
  probeTimestamp = '2026-12-23T10:50:00Z';
  await vi.advanceTimersByTimeAsync(HEALTH_POLL_INTERVAL);

  await eventually(() => {
    expect(probeCard.querySelector('[role="status"]')).toBeNull();
  });

  const conflictAlert = conflictCard.querySelector('[role="alert"]');
  expect(conflictAlert?.textContent).toContain('Provider is still referenced by route default-chat.');
  expect(conflictAlert?.querySelector('a')?.getAttribute('href')).toContain('providers/prov-conflict');

  // Operator can still explicitly dismiss the conflict alert
  clickButton(conflictCard, 'Dismiss');
  expect(conflictCard.querySelector('[role="alert"]')).toBeNull();
});

it('displays open circuit expiry on provider cards while hiding Reset circuit for read-only principals', async () => {
  serve(
    routes({
      'GET /api/v1/health/ready': readyPayload(),
      'GET /api/v1/provider-health': {
        window_minutes: 15,
        items: [
          providerItem({
            provider_id: 'prov-open',
            provider_name: 'OpenAI Tripped',
            status: 'unavailable',
            circuit_open_until: '2026-12-23T11:00:00Z'
          }),
          providerItem({
            provider_id: 'prov-closed',
            provider_name: 'Anthropic Healthy',
            status: 'healthy',
            circuit_open_until: null
          })
        ]
      }
    }),
    ['read']
  );

  const { target } = mountWithState(HealthPage, undefined, { attach: true });
  await eventually(() => expect(target.querySelectorAll('article.provider-card')).toHaveLength(2));

  const openCard = findCard(target, 'OpenAI Tripped');
  expect(openCard.textContent).toContain('Circuit breaker');
  expect(openCard.textContent).toContain('Open until');
  expect(findButton(openCard, 'Reset circuit')).toBeUndefined();

  const closedCard = findCard(target, 'Anthropic Healthy');
  expect(closedCard.textContent).not.toContain('Circuit breaker');
  expect(findButton(closedCard, 'Reset circuit')).toBeUndefined();
});

it('resets an open circuit breaker, shows feedback, refetches provider health, and surfaces reset errors', async () => {
  let healthCalls = 0;
  let circuitOpenUntil: string | null = '2026-12-23T11:00:00Z';
  let resetCalls = 0;
  let failReset = false;

  serve(
    routes({
      'GET /api/v1/health/ready': readyPayload(),
      'GET /api/v1/provider-health': () => {
        healthCalls += 1;
        return {
          window_minutes: 15,
          items: [
            providerItem({
              provider_id: 'prov-open',
              provider_name: 'OpenAI Tripped',
              status: circuitOpenUntil ? 'unavailable' : 'healthy',
              circuit_open_until: circuitOpenUntil
            }),
            providerItem({
              provider_id: 'prov-closed',
              provider_name: 'Anthropic Healthy',
              status: 'healthy',
              circuit_open_until: null
            })
          ]
        };
      },
      'POST /api/v1/provider-health/*/reset-circuit': (_req, [id]) => {
        resetCalls += 1;
        if (failReset) {
          return problem(503, 'Shared fleet health state is unavailable.');
        }
        circuitOpenUntil = null;
        return json({ provider_id: id, reset: true });
      }
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(HealthPage, undefined, { attach: true });
  await eventually(() => expect(target.querySelectorAll('article.provider-card')).toHaveLength(2));
  const initialHealthCalls = healthCalls;

  const openCard = findCard(target, 'OpenAI Tripped');
  const closedCard = findCard(target, 'Anthropic Healthy');

  expect(openCard.textContent).toContain('Circuit breaker');
  expect(findButton(openCard, 'Reset circuit')).toBeDefined();
  expect(findButton(closedCard, 'Reset circuit')).toBeUndefined();

  // First try failing reset -> inline alert, circuit still open
  failReset = true;
  clickButton(openCard, 'Reset circuit');
  await eventually(() => {
    const alert = openCard.querySelector('[role="alert"]');
    expect(alert?.textContent).toContain('Shared fleet health state is unavailable.');
  });
  expect(resetCalls).toBe(1);
  expect(openCard.textContent).toContain('Circuit breaker');

  // Succeeding reset -> inline status, health refetches, circuit row & button clear
  failReset = false;
  clickButton(openCard, 'Reset circuit');
  await eventually(() => {
    expect(resetCalls).toBe(2);
    expect(healthCalls).toBeGreaterThan(initialHealthCalls);
    const status = openCard.querySelector('[role="status"]');
    expect(status?.textContent).toContain('Circuit breaker reset.');
    expect(openCard.textContent).not.toContain('Circuit breaker\n');
    expect(findButton(openCard, 'Reset circuit')).toBeUndefined();
  });
});

it('restores focus to Test connection when dismissing card feedback and falls back to View requests when disabled', async () => {
  serve(
    routes({
      'GET /api/v1/health/ready': readyPayload(),
      'GET /api/v1/provider-health': {
        window_minutes: 15,
        items: [providerItem({ provider_id: 'prov-1', provider_name: 'OpenAI Production', status: 'degraded' })]
      },
      'GET /api/v1/providers/*': (_req, [id]) => providerDetail(id, 'OpenAI Production', 'etag-1'),
      'POST /api/v1/providers/*/probe': (_req, [id]) => probeReply(id, true, 'Upstream reachable', 'etag-2')
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(HealthPage, undefined, { attach: true });
  await eventually(() => expect(target.querySelectorAll('article.provider-card')).toHaveLength(1));

  const card = findCard(target, 'OpenAI Production');
  clickButton(card, 'Test connection');
  await eventually(() => expect(card.querySelector('.provider-feedback')).not.toBeNull());

  const dismissBtn = findButton(card, 'Dismiss')!;
  dismissBtn.focus();
  dismissBtn.click();

  await eventually(() => {
    expect(card.querySelector('.provider-feedback')).toBeNull();
    expect(document.activeElement).toBe(findButton(card, 'Test connection'));
  });

  // When Test connection is disabled (or absent for read-only users), focus falls back to View requests
  clickButton(card, 'Test connection');
  await eventually(() => expect(card.querySelector('.provider-feedback')).not.toBeNull());

  const testBtn = findButton(card, 'Test connection')!;
  testBtn.disabled = true;
  const dismissAgain = findButton(card, 'Dismiss')!;
  dismissAgain.focus();
  dismissAgain.click();

  const requestsLink = card.querySelector<HTMLAnchorElement>('a.requests-link')!;
  await eventually(() => {
    expect(card.querySelector('.provider-feedback')).toBeNull();
    expect(document.activeElement).toBe(requestsLink);
  });
});

it('recovers focus when a background poll supersedes a focused probe banner without stealing focus from other controls', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
  onTestFinished(() => {
    vi.useRealTimers();
  });

  let probeTimestamp = '2026-12-23T10:39:00Z';

  serve(
    routes({
      'GET /api/v1/health/ready': readyPayload(),
      'GET /api/v1/provider-health': () => ({
        window_minutes: 15,
        items: [
          providerItem({
            provider_id: 'prov-1',
            provider_name: 'OpenAI Primary',
            status: 'degraded',
            last_probe_at: probeTimestamp
          })
        ]
      }),
      'GET /api/v1/providers/*': (_req, [id]) => providerDetail(id, 'OpenAI Primary', 'etag-1'),
      'POST /api/v1/providers/*/probe': (_req, [id]) => probeReply(id, true, 'Upstream reachable', 'etag-2')
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(HealthPage, undefined, { attach: true });
  await eventually(() => expect(target.querySelectorAll('article.provider-card')).toHaveLength(1));

  const card = findCard(target, 'OpenAI Primary');

  // Case 1: Focus is inside the banner when poll supersedes it -> focus recovers to Test connection
  clickButton(card, 'Test connection');
  await eventually(() => expect(card.querySelector('.provider-feedback')).not.toBeNull());
  findButton(card, 'Dismiss')!.focus();

  probeTimestamp = '2026-12-23T10:50:00Z';
  await vi.advanceTimersByTimeAsync(HEALTH_POLL_INTERVAL);

  await eventually(() => {
    expect(card.querySelector('.provider-feedback')).toBeNull();
    expect(document.activeElement).toBe(findButton(card, 'Test connection'));
  });

  // Case 2: Focus is on an unrelated control when poll supersedes banner -> focus is not stolen
  clickButton(card, 'Test connection');
  await eventually(() => expect(card.querySelector('.provider-feedback')).not.toBeNull());
  const windowSelect = target.querySelector<HTMLSelectElement>('select')!;
  windowSelect.focus();
  expect(document.activeElement).toBe(windowSelect);

  probeTimestamp = '2026-12-23T11:00:00Z';
  await vi.advanceTimersByTimeAsync(HEALTH_POLL_INTERVAL);

  await eventually(() => expect(card.querySelector('.provider-feedback')).toBeNull());
  expect(document.activeElement).toBe(windowSelect);
});
