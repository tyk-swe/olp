import { expect, it } from 'vitest';
import { flushSync } from 'svelte';
import { json, problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState } from '#test/mount.js';
import type { ProviderHealth } from '#lib/features/health/api.js';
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
    expect(status?.textContent).toContain('Provider disabled in runtime generation 12.');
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
    expect(disabledCard.querySelector('[role="status"]')?.textContent).toContain('Activated in runtime generation 15.');
  });
});
