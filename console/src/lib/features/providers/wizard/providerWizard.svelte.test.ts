import { describe, expect, it, vi } from 'vitest';
import { flushSync } from 'svelte';
import { json, problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import {
  clickButton,
  findButton,
  findControl,
  mountWithState,
  reportedError,
  setFieldValue,
  submitForm,
  type MountOptions
} from '#test/mount.js';
import type { Provider } from '#lib/domain/providers/api.js';
import type { ProviderProbe } from '#lib/features/providers/providers.js';
import ProviderWizard from './ProviderWizard.svelte';
import {
  grantCompletion,
  grantEnrollment,
  provider as providerFixture,
  providerKind,
  providerModel,
  providerProfile
} from '#lib/features/providers/test/fixtures.js';

const spec = providerKind();
const savedProvider = providerFixture({ id: 'provider-id' });

const activatable = (overrides: Partial<Provider> = {}): Provider =>
  providerFixture({
    ...savedProvider,
    capability_count: 1,
    certified_capability_count: 1,
    enabled_model_count: 1,
    model_count: 1,
    connector_ready: true,
    last_probe_at: '2026-01-02T00:00:00Z',
    last_probe_status: 'succeeded',
    ...overrides
  });

function probeResponse(succeeded: boolean): Response {
  const body: ProviderProbe = {
    checked_at: '2026-01-01T00:00:00Z',
    detail: succeeded ? 'Connection succeeded' : 'Connection failed',
    probe_type: 'connection',
    provider_id: savedProvider.id,
    succeeded
  };
  return Response.json(body, { headers: { ETag: savedProvider.etag } });
}

function refusal(status: number, field: string, message: string): Response {
  return json(
    { title: 'Refused', status, detail: message, errors: { [field]: [{ code: 'validation_failed', message }] } },
    status
  );
}

const grantKind = providerKind({
  default_auth_mode: 'grant',
  auth_modes: [{ mode: 'grant', label: 'Upstream sign-in', credential: 'grant' }]
});

function serveWizard({
  kind = spec,
  probe = vi.fn(() => probeResponse(true)),
  saved = () => savedProvider,
  endpoints = {},
  operations = ['read', 'configure']
}: {
  kind?: typeof spec;
  probe?: () => Response;
  saved?: () => Provider;
  endpoints?: Parameters<typeof routes>[0];
  operations?: Parameters<typeof serve>[1];
} = {}) {
  const create = vi.fn<(request: Request) => Promise<Response>>(async () => {
    return json({ id: savedProvider.id });
  });
  const table = routes({
    'GET /api/v1/provider-kinds': { items: [kind] },
    'GET /api/v1/provider-profiles': {
      items: [providerProfile({ kind: kind.kind, authentication: [kind.default_auth_mode] })]
    },
    'GET /api/v1/provider-vendors': [],
    'POST /api/v1/providers': create,
    [`POST /api/v1/providers/${savedProvider.id}/discovery`]: () => saved(),
    [`GET /api/v1/providers/${savedProvider.id}/models`]: () => ({
      items: saved().enabled_model_count ? [providerModel({ enabled: true })] : [],
      provider: saved()
    }),
    [`POST /api/v1/providers/${savedProvider.id}/probe`]: (request) => {
      expect(request.headers.get('If-Match')).toBe(`"${savedProvider.etag}"`);
      return probe();
    },
    'GET /api/v1/provider-kinds/openai_compatible/capabilities': { provider_kind: kind.kind, capabilities: [] },
    ...endpoints
  });
  serve(table, operations);
  return { create, probe };
}

async function openWizard(options?: MountOptions) {
  const { target } = mountWithState(ProviderWizard, {}, { ...options, attach: true });
  const page = document.createElement('main');
  document.body.append(page);
  page.append(target);
  const wizard = {
    target,
    field: (label: string) => findControl(target, label),
    textarea: (label: string) => findControl(target, label, HTMLTextAreaElement),
    type: (label: string, value: string) => setFieldValue(findControl(target, label), value),
    typeArea: (label: string, value: string) => setFieldValue(findControl(target, label, HTMLTextAreaElement), value),
    summary: () => target.querySelector('[data-error-summary]')?.textContent?.trim(),
    step: () => target.querySelector('[aria-current="step"]')?.textContent,
    shows: (text: string) => eventually(() => expect(target.textContent).toContain(text)),
    async press(label: string) {
      await eventually(() => expect(findButton(target, label)?.disabled).toBe(false));
      clickButton(target, label);
    },
    async fill(credential = 'secret') {
      wizard.type('Provider name', 'Service');
      wizard.type('Endpoint', 'https://example.test/v1');
      wizard.type('API key', credential);
    },
    async save() {
      await wizard.fill();
      submitForm(target);
      await wizard.shows('Activate provider');
    }
  };
  await eventually(() => expect(wizard.field('Endpoint')).toBeDefined());
  flushSync();
  return wizard;
}

function requestIds(send: { mock: { calls: [Request][] } }) {
  return send.mock.calls.map(([request]) => request.headers.get('Idempotency-Key'));
}

describe('provider wizard', () => {
  it('reports each missing connection value at its field', async () => {
    const { create } = serveWizard();
    const wizard = await openWizard();

    wizard.type('Provider name', '');
    submitForm(wizard.target);

    await eventually(() => expect(document.activeElement).toBe(wizard.field('Provider name')));
    expect(reportedError(wizard.field('Provider name'))).toBe('Enter a provider name.');
    expect(reportedError(wizard.field('Endpoint'))).toBe('Enter the endpoint.');
    expect(reportedError(wizard.field('API key'))).toBe('Enter the credential.');
    expect(wizard.summary()).toBeUndefined();
    expect(create).not.toHaveBeenCalled();
  });

  it('reports an invalid external credential reference at its field', async () => {
    const { create } = serveWizard();
    const wizard = await openWizard();
    await wizard.fill();
    wizard.target.querySelector<HTMLInputElement>('input[type="checkbox"]')?.click();
    flushSync();
    const reference = wizard.textarea('External credential reference');
    setFieldValue(reference, '{broken');

    submitForm(wizard.target);

    await eventually(() =>
      expect(reportedError(reference)).toBe('Enter a JSON object with store, secret_id and version.')
    );
    expect(create).not.toHaveBeenCalled();
  });

  it('saves without probing and discards the pasted credential', async () => {
    const { create, probe } = serveWizard();
    const wizard = await openWizard();

    await wizard.save();

    expect(await create.mock.calls[0][0].clone().json()).toMatchObject({
      name: 'Service',
      credential: 'secret',
      configuration: { kind: 'openai_compatible', endpoint: 'https://example.test/v1', auth_mode: 'api_key' }
    });
    expect(probe).not.toHaveBeenCalled();
    expect(wizard.step()).toContain('Select models & activate');
    await wizard.press('Back');
    expect(wizard.field('Provider name').value).toBe('Service');
    expect(wizard.field('API key').value).toBe('');
  });

  it('signs in upstream without requiring a probe', async () => {
    const enrollments = `/api/v1/providers/${savedProvider.id}/grant-enrollments`;
    const startSignIn = vi.fn(() => grantEnrollment({ provider_id: savedProvider.id }));
    const continueSignIn = vi.fn(async (request: Request) => {
      expect(await request.json()).toEqual({ input: 'returned-code' });
      return grantCompletion({ provider_id: savedProvider.id, credential_version: 1, etag: savedProvider.etag });
    });
    const { probe } = serveWizard({
      kind: grantKind,
      endpoints: {
        [`POST ${enrollments}`]: startSignIn,
        [`POST ${enrollments}/enrollment-id/continue`]: continueSignIn
      }
    });
    const wizard = await openWizard();
    wizard.type('Provider name', 'Service');
    wizard.type('Endpoint', 'https://example.test/v1');

    submitForm(wizard.target);

    await wizard.shows('Sign in upstream');
    expect(probe).not.toHaveBeenCalled();
    wizard.type('Paste back the callback URL or code the upstream returned', 'returned-code');
    await wizard.press('Continue');
    await wizard.shows('Activate provider');
    expect(startSignIn).toHaveBeenCalledOnce();
    expect(continueSignIn).toHaveBeenCalledOnce();
    expect(probe).not.toHaveBeenCalled();
  });

  it('opens manual entry if discovery fails', async () => {
    serveWizard({
      endpoints: { [`POST /api/v1/providers/${savedProvider.id}/discovery`]: () => problem(503, 'Unavailable') }
    });
    const wizard = await openWizard();
    await wizard.save();
    await wizard.shows('Discovery failed');
    expect(wizard.textarea('Upstream model identifiers').closest('details')?.open).toBe(true);
  });

  it('lists a refusal that no field of the form can show', async () => {
    const { create } = serveWizard();
    create.mockResolvedValueOnce(refusal(422, 'configuration.options.models', 'A model override is invalid.'));
    const wizard = await openWizard();
    await wizard.fill();

    submitForm(wizard.target);

    await eventually(() => expect(wizard.summary()).toContain('A model override is invalid.'));
    expect(wizard.summary()).toContain('validation_failed');
  });

  it('starts a blank connection after the copied one is activated', async () => {
    const confirm = vi.fn();
    vi.stubGlobal('confirm', confirm);
    let state: Provider['state'] = 'draft';
    serveWizard({
      saved: () => activatable({ state }),
      endpoints: {
        'GET /api/v1/providers/source': { ...savedProvider, id: 'source', name: 'Original' },
        [`POST /api/v1/providers/${savedProvider.id}/activate`]: () => {
          state = 'active';
          return { runtime_generation: { sequence: 7 } };
        }
      }
    });
    window.history.replaceState({}, '', '?copy=source');
    const wizard = await openWizard();
    await eventually(() => expect(wizard.field('Provider name').value).toBe('Original copy'));
    wizard.type('API key', 'secret');
    submitForm(wizard.target);
    await wizard.press('Activate provider');
    await wizard.shows('Provider activated');
    expect(confirm).not.toHaveBeenCalled();

    await wizard.press('Add another');

    await eventually(() => expect(wizard.field('Provider name').value).toBe(spec.label));
    expect(wizard.field('Endpoint').value).toBe('');
    expect(wizard.field('API key').value).toBe('');
    expect(wizard.step()).toContain('Connect');
    expect(wizard.target.textContent).not.toContain('runtime generation');
    window.history.replaceState({}, '', window.location.pathname);
  });

  it('retries publication without activating twice or losing the selected project and slug', async () => {
    const saved = () => activatable({ project_id: 'project', pending_activation: false });
    const activate = vi.fn(() => json({ runtime_generation: { sequence: 42 } }));
    const publish = vi
      .fn<(request: Request) => Response>(() => json({ slug: 'chat' }))
      .mockReturnValueOnce(problem(503, 'Unavailable'));
    serveWizard({
      saved,
      endpoints: {
        [`GET /api/v1/providers/${savedProvider.id}/models`]: () => ({
          items: [
            providerModel({
              enabled: true,
              capabilities: [{ operation: 'generation', surface: 'openai', mode: 'unary', source: 'declared' }]
            })
          ],
          provider: saved()
        }),
        [`POST /api/v1/providers/${savedProvider.id}/activate`]: activate,
        'POST /api/v1/routes': publish
      }
    });
    const wizard = await openWizard();
    await wizard.save();
    wizard.type('Model slug', 'chat');
    await wizard.press('Activate & publish');
    await wizard.shows('Retry publication');
    expect(wizard.field('Model slug').value).toBe('chat');
    await wizard.press('Retry publication');
    await wizard.shows('Route chat is published');
    expect(activate).toHaveBeenCalledTimes(1);
    expect(publish).toHaveBeenCalledTimes(2);
    const [first, second] = requestIds(publish);
    expect(first).toBeTruthy();
    expect(second).toBe(first);
    expect(await publish.mock.calls[1][0].json()).toMatchObject({
      slug: 'chat',
      project_id: 'project',
      operations: ['generation'],
      targets: [{ provider_id: savedProvider.id, provider_model: 'fixture' }]
    });
  });

  it('preserves the request identity after an uncertain activation', async () => {
    let state: Provider['state'] = 'draft';
    const activate = vi
      .fn<(request: Request) => Response>(() => {
        state = 'active';
        return json({ runtime_generation: { sequence: 42 } });
      })
      .mockReturnValueOnce(problem(503, 'Unavailable'));
    serveWizard({
      saved: () => activatable({ state }),
      endpoints: { [`POST /api/v1/providers/${savedProvider.id}/activate`]: activate }
    });
    const wizard = await openWizard();
    await wizard.save();

    await wizard.press('Activate provider');
    await eventually(() => expect(wizard.summary()).toBe('Unavailable'));
    await wizard.press('Activate provider');
    await wizard.shows('Provider activated');

    const [first, second] = requestIds(activate);
    expect(first).toBeTruthy();
    expect(second).toBe(first);
  });

  it('publishes multiple selected models in one atomic batch with editable slugs and skipped summary', async () => {
    const saved = () =>
      activatable({
        name: 'OpenAI',
        project_id: 'project',
        pending_activation: false,
        enabled_model_count: 3,
        model_count: 3
      });
    const activate = vi.fn(() => json({ runtime_generation: { sequence: 50 } }));
    const publishBatch = vi.fn<(request: Request) => Response>(() =>
      json(
        {
          created: [
            { id: 'r1', slug: 'openai/gpt-4o-custom', state: 'active' },
            { id: 'r2', slug: 'openai/o3-mini', state: 'active' }
          ],
          skipped: [{ slug: 'openai/gpt-4o-mini', reason: 'route_exists' }],
          runtime_generation: { sequence: 51 }
        },
        201
      )
    );
    const cap = [{ operation: 'generation', surface: 'openai', mode: 'unary', source: 'declared' }];
    serveWizard({
      saved,
      endpoints: {
        [`GET /api/v1/providers/${savedProvider.id}/models`]: () => ({
          items: [
            providerModel({
              id: 'm1',
              upstream_model: 'gpt-4o',
              display_name: 'GPT-4o',
              enabled: true,
              capabilities: cap
            }),
            providerModel({
              id: 'm2',
              upstream_model: 'gpt-4o-mini',
              display_name: 'GPT-4o Mini',
              enabled: true,
              capabilities: cap
            }),
            providerModel({
              id: 'm3',
              upstream_model: 'o3-mini',
              display_name: 'o3-mini',
              enabled: true,
              capabilities: cap
            })
          ],
          provider: saved()
        }),
        [`POST /api/v1/providers/${savedProvider.id}/activate`]: activate,
        'POST /api/v1/routes/batch': publishBatch
      }
    });

    const wizard = await openWizard();
    await wizard.save();
    await wizard.shows('Bulk route publication');
    await wizard.shows('Activate & publish 3 routes');

    const slugInput = wizard.target.querySelector<HTMLInputElement>('input[aria-label="Route slug for gpt-4o"]');
    expect(slugInput?.value).toBe('openai/gpt-4o');
    setFieldValue(slugInput!, 'openai/gpt-4o-custom');
    flushSync();

    await wizard.press('Activate & publish 3 routes');
    await wizard.shows('Provider activated');
    await wizard.shows('2 routes published (1 existing slug skipped).');
    await wizard.shows('openai/gpt-4o-mini');
    expect(wizard.target.querySelector('a[href="/routes"]')?.textContent).toContain('View routes');

    expect(activate).toHaveBeenCalledTimes(1);
    expect(publishBatch).toHaveBeenCalledTimes(1);
    expect(await publishBatch.mock.calls[0][0].json()).toMatchObject({
      conflict_policy: 'skip_existing',
      routes: [
        { slug: 'openai/gpt-4o-custom', project_id: 'project', targets: [{ provider_model: 'gpt-4o' }] },
        { slug: 'openai/gpt-4o-mini', project_id: 'project', targets: [{ provider_model: 'gpt-4o-mini' }] },
        { slug: 'openai/o3-mini', project_id: 'project', targets: [{ provider_model: 'o3-mini' }] }
      ]
    });
  });

  it('blocks bulk publish when slugs are invalid or duplicated', async () => {
    const saved = () =>
      activatable({
        name: 'OpenAI',
        project_id: 'project',
        pending_activation: false,
        enabled_model_count: 2,
        model_count: 2
      });
    const cap = [{ operation: 'generation', surface: 'openai', mode: 'unary', source: 'declared' }];
    serveWizard({
      saved,
      endpoints: {
        [`GET /api/v1/providers/${savedProvider.id}/models`]: () => ({
          items: [
            providerModel({
              id: 'm1',
              upstream_model: 'gpt-4o',
              display_name: 'GPT-4o',
              enabled: true,
              capabilities: cap
            }),
            providerModel({
              id: 'm2',
              upstream_model: 'o3-mini',
              display_name: 'o3-mini',
              enabled: true,
              capabilities: cap
            })
          ],
          provider: saved()
        })
      }
    });

    const wizard = await openWizard();
    await wizard.save();
    await wizard.shows('Activate & publish 2 routes');

    const firstSlug = wizard.target.querySelector<HTMLInputElement>('input[aria-label="Route slug for gpt-4o"]')!;
    setFieldValue(firstSlug, 'openai/o3-mini');
    flushSync();

    await wizard.shows('Duplicate slug in this batch.');
    expect(findButton(wizard.target, 'Activate & publish 2 routes')?.disabled).toBe(true);
  });

  it.each([
    { usableKey: false, expectedLabel: 'Create an API key', expectedHref: '/keys/new' },
    { usableKey: true, expectedLabel: 'Test in Playground', expectedHref: '/playground?route=chat' }
  ])(
    'offers $expectedLabel as the primary action after auto-publishing when usable_api_key is $usableKey',
    async ({ usableKey, expectedLabel, expectedHref }) => {
      const saved = () => activatable({ project_id: 'project', pending_activation: false });
      serveWizard({
        saved,
        operations: ['read', 'configure', 'keys', 'playground'],
        endpoints: {
          [`GET /api/v1/providers/${savedProvider.id}/models`]: () => ({
            items: [
              providerModel({
                enabled: true,
                capabilities: [{ operation: 'generation', surface: 'openai', mode: 'unary', source: 'declared' }]
              })
            ],
            provider: saved()
          }),
          [`POST /api/v1/providers/${savedProvider.id}/activate`]: () => json({ runtime_generation: { sequence: 1 } }),
          'POST /api/v1/routes': () => json({ slug: 'chat' }),
          'GET /api/v1/overview': {
            active_providers: 1,
            enabled_models: 1,
            active_routes: 1,
            usable_api_key: usableKey
          }
        }
      });
      const wizard = await openWizard();
      await wizard.save();
      wizard.type('Model slug', 'chat');
      await wizard.press('Activate & publish');
      await wizard.shows('Route chat is published');

      await eventually(() => {
        const primary = wizard.target.querySelector<HTMLAnchorElement>('.form-actions a.button-primary');
        expect(primary?.textContent?.trim()).toBe(expectedLabel);
        expect(primary?.getAttribute('href')).toMatch(new RegExp(`${expectedHref.replace(/[?]/g, '\\?')}$`));
      });
      expect(wizard.target.querySelector('a.button-secondary[href$="/routes"]')?.textContent?.trim()).toBe(
        'View routes'
      );
    }
  );

  it('tests the connection before saving, shows success feedback, and preserves the credential', async () => {
    const draftProbe = vi.fn(async (request: Request) => {
      expect(await request.json()).toMatchObject({
        credential: 'secret',
        configuration: { kind: 'openai_compatible', endpoint: 'https://example.test/v1', auth_mode: 'api_key' }
      });
      return json({
        checked_at: '2026-01-01T00:00:00Z',
        detail: 'Reached the upstream; 2 models listed.',
        discovered_models: 2,
        probe_type: 'models',
        succeeded: true
      });
    });
    const { create } = serveWizard({ endpoints: { 'POST /api/v1/providers/probe': draftProbe } });
    const wizard = await openWizard();
    await wizard.fill('secret');

    await wizard.press('Test connection');

    await wizard.shows('Connection succeeded: Reached the upstream; 2 models listed.');
    expect(draftProbe).toHaveBeenCalledOnce();
    expect(create).not.toHaveBeenCalled();
    expect(wizard.field('API key').value).toBe('secret');
    expect(wizard.step()).toContain('Connect');
  });

  it('shows inline error feedback when the pre-save connection test fails without saving', async () => {
    const draftProbe = vi.fn(() =>
      json({
        checked_at: '2026-01-01T00:00:00Z',
        detail: 'The upstream rejected the credential (HTTP 401).',
        discovered_models: null,
        probe_type: 'models',
        succeeded: false
      })
    );
    const { create } = serveWizard({ endpoints: { 'POST /api/v1/providers/probe': draftProbe } });
    const wizard = await openWizard();
    await wizard.fill('wrong-key');

    await wizard.press('Test connection');

    await eventually(() => expect(wizard.summary()).toContain('The upstream rejected the credential (HTTP 401).'));
    expect(draftProbe).toHaveBeenCalledOnce();
    expect(create).not.toHaveBeenCalled();
    expect(wizard.field('API key').value).toBe('wrong-key');
    expect(wizard.step()).toContain('Connect');
  });

  it('hides Test connection for grant-enrolled providers that require upstream sign-in', async () => {
    serveWizard({ kind: grantKind });
    const wizard = await openWizard();
    expect(findButton(wizard.target, 'Test connection')).toBeUndefined();
  });

  it('clears test success and error banners when editing inputs or switching connectors', async () => {
    const secondKind = providerKind({ kind: 'anthropic', label: 'Anthropic', presets: [] });
    let succeed = true;
    const draftProbe = vi.fn(() =>
      json({
        checked_at: '2026-01-01T00:00:00Z',
        detail: succeed ? 'Reached the upstream; 2 models listed.' : 'The upstream rejected the credential (HTTP 401).',
        discovered_models: succeed ? 2 : null,
        probe_type: 'models',
        succeeded: succeed
      })
    );
    serveWizard({
      endpoints: {
        'GET /api/v1/provider-kinds': { items: [spec, secondKind] },
        'GET /api/v1/provider-profiles': {
          items: [
            providerProfile({ kind: spec.kind, authentication: [spec.default_auth_mode] }),
            providerProfile({
              id: 'anthropic-profile',
              kind: secondKind.kind,
              authentication: [secondKind.default_auth_mode]
            })
          ]
        },
        'POST /api/v1/providers/probe': draftProbe
      }
    });
    const wizard = await openWizard();
    await wizard.fill('secret');

    await wizard.press('Test connection');
    await wizard.shows('Connection succeeded: Reached the upstream; 2 models listed.');

    wizard.type('Endpoint', 'https://edited.example.test/v1');
    flushSync();
    expect(wizard.target.textContent).not.toContain('Connection succeeded:');

    succeed = false;
    await wizard.press('Test connection');
    await eventually(() => expect(wizard.summary()).toContain('The upstream rejected the credential (HTTP 401).'));

    const providerSelect = findControl(wizard.target, 'Provider', HTMLSelectElement);
    const otherOption = Array.from(providerSelect.options).find((option) => option.value !== providerSelect.value);
    expect(otherOption).toBeDefined();
    providerSelect.value = otherOption!.value;
    providerSelect.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();
    expect(wizard.summary()).toBeUndefined();
  });

  it('tests a saved provider after clicking Back using the stored credential and refreshes its ETag', async () => {
    let currentEtag = savedProvider.etag;
    const seenIfMatch: (string | null)[] = [];
    const saved = () => providerFixture({ ...savedProvider, etag: currentEtag });
    const draftProbe = vi.fn();
    const savedProbe = vi.fn((request: Request) => {
      seenIfMatch.push(request.headers.get('If-Match'));
      currentEtag = `etag-${seenIfMatch.length + 1}`;
      const body: ProviderProbe = {
        checked_at: '2026-01-01T00:00:00Z',
        detail: 'Reached the upstream; 2 models listed.',
        discovered_models: 2,
        probe_type: 'models',
        provider_id: savedProvider.id,
        succeeded: true
      };
      return Response.json(body, { headers: { ETag: currentEtag } });
    });
    serveWizard({
      saved,
      endpoints: {
        'POST /api/v1/providers/probe': draftProbe,
        [`POST /api/v1/providers/${savedProvider.id}/probe`]: savedProbe
      }
    });
    const wizard = await openWizard();
    await wizard.save();
    await wizard.press('Back');
    expect(wizard.field('API key').value).toBe('');

    await wizard.press('Test connection');
    await wizard.shows('Connection succeeded: Reached the upstream; 2 models listed.');
    expect(savedProbe).toHaveBeenCalledOnce();
    expect(draftProbe).not.toHaveBeenCalled();

    await wizard.press('Test connection');
    await eventually(() => expect(savedProbe).toHaveBeenCalledTimes(2));
    expect(seenIfMatch).toEqual([`"${savedProvider.etag}"`, '"etag-2"']);
  });

  it('uses the draft probe endpoint after clicking Back when a new credential is entered', async () => {
    const draftProbe = vi.fn(async (request: Request) => {
      expect(await request.json()).toMatchObject({
        credential: 'rotated-secret',
        configuration: { kind: 'openai_compatible', endpoint: 'https://example.test/v1', auth_mode: 'api_key' }
      });
      return json({
        checked_at: '2026-01-01T00:00:00Z',
        detail: 'Reached the upstream with new key.',
        discovered_models: 1,
        probe_type: 'models',
        succeeded: true
      });
    });
    const { probe } = serveWizard({ endpoints: { 'POST /api/v1/providers/probe': draftProbe } });
    const wizard = await openWizard();
    await wizard.save();
    await wizard.press('Back');

    wizard.type('API key', 'rotated-secret');
    await wizard.press('Test connection');

    await wizard.shows('Connection succeeded: Reached the upstream with new key.');
    expect(draftProbe).toHaveBeenCalledOnce();
    expect(probe).not.toHaveBeenCalled();
  });

  it('warns instead of probing stale saved settings when configuration changed after clicking Back with a blank credential', async () => {
    const draftProbe = vi.fn();
    const { probe } = serveWizard({ endpoints: { 'POST /api/v1/providers/probe': draftProbe } });
    const wizard = await openWizard();
    await wizard.save();
    await wizard.press('Back');

    wizard.type('Endpoint', 'https://changed.example.test/v1');
    await wizard.press('Test connection');

    await eventually(() =>
      expect(wizard.summary()).toContain('Enter the credential or save changes before testing the updated connection.')
    );
    expect(probe).not.toHaveBeenCalled();
    expect(draftProbe).not.toHaveBeenCalled();

    wizard.type('Endpoint', 'https://changed-again.example.test/v1');
    flushSync();
    expect(wizard.summary()).toBeUndefined();
  });

  it('batches toggled models in chunks of 64 via setProviderModels and threads ETags into activation', async () => {
    let currentEtag = 'etag-0';
    let state: Provider['state'] = 'draft';
    const initialModels = [
      providerModel({ id: 'm-disable-1', upstream_model: 'old-model-1', display_name: 'Old Model 1', enabled: true }),
      providerModel({ id: 'm-disable-2', upstream_model: 'old-model-2', display_name: 'Old Model 2', enabled: true }),
      ...Array.from({ length: 70 }, (_, idx) => {
        const n = String(idx + 1).padStart(3, '0');
        return providerModel({
          id: `m-enable-${n}`,
          upstream_model: `model-${n}`,
          display_name: `Model ${n}`,
          enabled: false
        });
      })
    ];
    const currentItems = initialModels.map((item) => ({ ...item }));
    const saved = () =>
      activatable({
        state,
        etag: currentEtag,
        model_count: currentItems.length,
        enabled_model_count: currentItems.filter((item) => item.enabled).length
      });

    const batchCalls: { ifMatch: string | null; modelIds: string[]; enabled: boolean }[] = [];
    const batchPatch = vi.fn(async (request: Request) => {
      const body = (await request.json()) as { model_ids: string[]; enabled: boolean };
      batchCalls.push({ ifMatch: request.headers.get('If-Match'), modelIds: body.model_ids, enabled: body.enabled });
      const changed = new Set(body.model_ids);
      for (const item of currentItems) {
        if (changed.has(item.id)) item.enabled = body.enabled;
      }
      currentEtag = `etag-${batchCalls.length}`;
      return json(saved());
    });
    const singlePatch = vi.fn(() => {
      throw new Error('Expected wizard activation to use batch PATCH instead of single-model PATCH.');
    });
    const activate = vi.fn((request: Request) => {
      expect(request.headers.get('If-Match')).toBe(`"${currentEtag}"`);
      state = 'active';
      return json({ runtime_generation: { sequence: 99 } });
    });

    const singleEndpoints = Object.fromEntries(
      initialModels.map((item) => [`PATCH /api/v1/providers/${savedProvider.id}/models/${item.id}`, singlePatch])
    );

    serveWizard({
      saved,
      endpoints: {
        [`GET /api/v1/providers/${savedProvider.id}/models`]: () => ({ items: currentItems, provider: saved() }),
        [`PATCH /api/v1/providers/${savedProvider.id}/models`]: batchPatch,
        ...singleEndpoints,
        [`POST /api/v1/providers/${savedProvider.id}/activate`]: activate
      }
    });

    const wizard = await openWizard();
    await wizard.save();

    await wizard.press('Select all');
    flushSync();

    for (const model of [initialModels[0], initialModels[1]]) {
      const label = Array.from(wizard.target.querySelectorAll('label.check-field')).find((el) =>
        el.textContent?.includes(model.upstream_model)
      );
      expect(label).toBeDefined();
      label?.querySelector<HTMLInputElement>('input[type="checkbox"]')?.click();
    }
    flushSync();

    await wizard.press('Activate provider');
    await wizard.shows('Provider activated');

    expect(singlePatch).not.toHaveBeenCalled();
    expect(batchPatch).toHaveBeenCalledTimes(3);
    expect(
      batchCalls.map((call) => ({ ifMatch: call.ifMatch, count: call.modelIds.length, enabled: call.enabled }))
    ).toEqual([
      { ifMatch: '"etag-0"', count: 64, enabled: true },
      { ifMatch: '"etag-1"', count: 6, enabled: true },
      { ifMatch: '"etag-2"', count: 2, enabled: false }
    ]);
    expect(batchCalls[0].modelIds.concat(batchCalls[1].modelIds)).toEqual(
      initialModels.slice(2).map((item) => item.id)
    );
    expect(batchCalls[2].modelIds).toEqual(['m-disable-1', 'm-disable-2']);
    expect(activate).toHaveBeenCalledTimes(1);
    expect(activate.mock.calls[0][0].headers.get('If-Match')).toBe('"etag-3"');
  });
});
