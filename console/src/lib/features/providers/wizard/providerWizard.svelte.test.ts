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
  endpoints = {}
}: {
  kind?: typeof spec;
  probe?: () => Response;
  saved?: () => Provider;
  endpoints?: Parameters<typeof routes>[0];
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
  serve(table, ['read', 'configure']);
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
  it('uses the selected vendor defaults without asking for a profile or endpoint', async () => {
    const direct = providerKind({ kind: 'gemini', label: 'Direct', fields: [] });
    const profile = providerProfile({ kind: direct.kind, id: 'gemini-generation', revision: 'test-revision' });
    const vendor = {
      id: 'direct-vendor',
      name: 'Direct vendor',
      connector: direct.kind,
      discovery: true,
      endpoint: 'https://example.test/direct',
      dialects: [profile.dialect]
    };
    const { create } = serveWizard({
      endpoints: {
        'GET /api/v1/provider-kinds': { items: [direct, spec] },
        'GET /api/v1/provider-profiles': { items: [profile, providerProfile()] },
        'GET /api/v1/provider-vendors': [vendor]
      }
    });
    const wizard = await openWizard();
    const picker = findControl(wizard.target, 'Provider', HTMLSelectElement);
    setFieldValue(picker, spec.kind);
    wizard.type('API key', 'old');
    setFieldValue(picker, vendor.id);
    expect(wizard.field('API key').value).toBe('');
    expect(wizard.field('Provider name').value).toBe(vendor.name);
    expect(wizard.field('Endpoint').closest('details')?.open).toBe(false);
    wizard.type('API key', 'new');
    await wizard.press('Connect & discover models');
    await wizard.shows('Activate provider');
    expect(await create.mock.calls[0][0].clone().json()).toMatchObject({
      name: vendor.name,
      credential: 'new',
      configuration: {
        kind: direct.kind,
        endpoint: vendor.endpoint,
        options: { vendor_id: vendor.id },
        auth_mode: direct.default_auth_mode,
        profile_id: profile.id,
        profile_revision: profile.revision
      }
    });
  });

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
    const reference = wizard.textarea('Pinned external credential reference');
    setFieldValue(reference, '{broken');

    submitForm(wizard.target);

    await eventually(() =>
      expect(reportedError(reference)).toBe('Enter a JSON object with store, secret_id and immutable version.')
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

  it('discovers models and applies the filtered selection against successive versions', async () => {
    const path = `/api/v1/providers/${savedProvider.id}`;
    const items = ['a', 'b', 'other'].map((id) =>
      providerModel({ id, upstream_model: id === 'other' ? id : `chat-${id}` })
    );
    const writes = vi.fn(async (request: Request) => {
      expect(await request.json()).toEqual({ enabled: true });
      return json({ ...savedProvider, etag: request.url.split('/').at(-1) });
    });
    const activate = vi.fn(() => json({ runtime_generation: { sequence: 2 } }));
    const discovered = { ...savedProvider, model_count: items.length, etag: 'discovered' };
    const discovery = vi.fn(() => json(discovered));
    serveWizard({
      endpoints: {
        [`GET ${path}/models`]: () =>
          discovery.mock.calls.length ? { provider: discovered, items } : { provider: savedProvider, items: [] },
        [`POST ${path}/discovery`]: discovery,
        [`PATCH ${path}/models/a`]: writes,
        [`PATCH ${path}/models/b`]: writes,
        [`POST ${path}/activate`]: (request) => {
          expect(request.headers.get('If-Match')).toBe('"b"');
          return activate();
        }
      }
    });
    const wizard = await openWizard();
    await wizard.save();
    setFieldValue(wizard.target.querySelector<HTMLInputElement>('input[type=search]')!, 'chat');
    await wizard.press('Select all');
    await wizard.press('Activate provider');
    await wizard.shows('Provider activated');
    expect(writes.mock.calls.map(([request]) => request.headers.get('If-Match'))).toEqual(['"discovered"', '"a"']);
    expect(activate).toHaveBeenCalledOnce();
    expect(wizard.target.querySelector('a[href="/routes/new"]')).toBeTruthy();
  });

  it('continues with the required model when the provider has no listing', async () => {
    const discovery = vi.fn<(request: Request) => Response>(() => json(activatable()));
    const { create } = serveWizard({
      kind: providerKind({ fields: [...spec.fields, { field: 'model', required: true, label: 'Model' }] }),
      saved: () => activatable(),
      endpoints: {
        [`PATCH /api/v1/providers/${savedProvider.id}`]: activatable(),
        [`POST /api/v1/providers/${savedProvider.id}/discovery`]: discovery,
        [`GET /api/v1/providers/${savedProvider.id}/models`]: () => ({
          provider: activatable(),
          items: [
            providerModel({ enabled: true }),
            ...(discovery.mock.calls.length
              ? [providerModel({ id: 'corrected', upstream_model: 'corrected', enabled: false })]
              : [])
          ]
        })
      }
    });
    const wizard = await openWizard();
    await wizard.fill();
    wizard.type('Model ID', 'fixture');
    await wizard.press('Save & continue');
    await wizard.shows('1 selected');
    expect(await create.mock.calls[0][0].clone().json()).toMatchObject({ model: 'fixture' });
    expect(discovery).not.toHaveBeenCalled();
    await wizard.press('Back');
    wizard.type('Model ID', ' corrected ');
    await wizard.press('Save & continue');
    await wizard.shows('corrected');
    await wizard.shows('1 selected');
    expect(wizard.field('corrected').checked).toBe(true);
    expect(await discovery.mock.calls[0][0].json()).toEqual({
      models: [{ upstream_model: 'corrected', display_name: 'corrected' }]
    });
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

  it('retries an uncertain save with the original values and request identity', async () => {
    const { create } = serveWizard();
    create.mockResolvedValueOnce(problem(503, 'Unavailable'));
    const wizard = await openWizard();
    await wizard.fill();

    submitForm(wizard.target);
    await eventually(() => expect(wizard.summary()).toBe('Unavailable'));
    submitForm(wizard.target);
    await wizard.shows('Activate provider');
    const [first, second] = requestIds(create);
    expect(first).toBeTruthy();
    expect(second).toBe(first);
  });

  it('shows a refused value at its field and saves the correction as a new request', async () => {
    const { create } = serveWizard();
    create.mockResolvedValueOnce(refusal(422, 'name', 'That name is already used.'));
    const wizard = await openWizard();
    await wizard.fill();

    submitForm(wizard.target);
    await eventually(() => expect(reportedError(wizard.field('Provider name'))).toBe('That name is already used.'));
    expect(wizard.summary()).toBeUndefined();
    wizard.type('Provider name', 'Second service');
    submitForm(wizard.target);
    await wizard.shows('Activate provider');

    const [first, second] = requestIds(create);
    expect(first).toBeTruthy();
    expect(second).not.toBe(first);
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

  it('uses the version from empty discovery for manual model declaration', async () => {
    const discovered = { ...savedProvider, etag: 'after-discovery' };
    const declared = { ...discovered, etag: 'after-declaration', model_count: 2 };
    const discovery = vi
      .fn<(request: Request) => Response>()
      .mockReturnValueOnce(json(discovered))
      .mockReturnValueOnce(json(declared));
    serveWizard({
      saved: () => [savedProvider, discovered, declared][discovery.mock.calls.length],
      endpoints: { [`POST /api/v1/providers/${savedProvider.id}/discovery`]: discovery }
    });
    const wizard = await openWizard();
    await wizard.save();

    await wizard.shows('No models found');
    await wizard.press('Add models');
    const identifiers = wizard.textarea('Upstream model identifiers');
    await eventually(() => expect(reportedError(identifiers)).toBe('Enter at least one upstream model identifier.'));
    await eventually(() => expect(document.activeElement).toBe(identifiers));
    expect(discovery).toHaveBeenCalledOnce();
    setFieldValue(identifiers, 'model-a\nmodel-b');
    await wizard.press('Add models');
    await eventually(() => expect(identifiers.value).toBe(''));

    const [[automatic], [manual]] = discovery.mock.calls;
    expect(automatic.headers.get('If-Match')).toBe(`"${savedProvider.etag}"`);
    expect(manual.headers.get('If-Match')).toBe(`"${discovered.etag}"`);
    expect(await automatic.json()).toEqual({ models: [] });
    expect(await manual.json()).toEqual({
      models: [
        { upstream_model: 'model-a', display_name: 'model-a' },
        { upstream_model: 'model-b', display_name: 'model-b' }
      ]
    });
    expect(wizard.summary()).toBeUndefined();
  });

  it('blocks discovery writes until a failed inventory refresh succeeds', async () => {
    const discovered = { ...savedProvider, etag: 'after-discovery' };
    const declared = { ...discovered, etag: 'after-declaration', model_count: 1 };
    const discovery = vi
      .fn<(request: Request) => Response>()
      .mockReturnValueOnce(json(discovered))
      .mockReturnValueOnce(json(declared));
    const retryStarted = Promise.withResolvers<void>();
    const resumeRefresh = Promise.withResolvers<void>();
    const failureShown = Promise.withResolvers<void>();
    const refresh = vi
      .fn(async () => {
        retryStarted.resolve();
        await resumeRefresh.promise;
        return json({ items: [], provider: discovered });
      })
      .mockImplementationOnce(async () => {
        failureShown.resolve();
        return problem(503, 'Inventory unavailable');
      });
    const path = `/api/v1/providers/${savedProvider.id}`;
    serveWizard({
      endpoints: {
        [`POST ${path}/discovery`]: discovery,
        [`GET ${path}/models`]: () => {
          if (discovery.mock.calls.length === 1) return refresh();
          return { items: [], provider: discovery.mock.calls.length === 0 ? savedProvider : declared };
        }
      }
    });
    const wizard = await openWizard();
    await wizard.save();
    await failureShown.promise;

    await wizard.shows('The discovered models could not be loaded.');
    willNotWrite();
    await wizard.press('Retry');
    await retryStarted.promise;
    try {
      willNotWrite();
    } finally {
      resumeRefresh.resolve();
    }

    await wizard.shows('No models found');
    const identifiers = wizard.textarea('Upstream model identifiers');
    setFieldValue(identifiers, 'model-a');
    await wizard.press('Add models');
    await eventually(() => expect(identifiers.value).toBe(''));
    expect(discovery.mock.calls[1][0].headers.get('If-Match')).toBe(`"${discovered.etag}"`);

    function willNotWrite() {
      for (const name of ['Activate provider', 'Add models']) {
        const button = findButton(wizard.target, name);
        expect(button?.disabled ?? true).toBe(true);
        button?.click();
      }
      expect(discovery).toHaveBeenCalledOnce();
    }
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

  it('retries refresh after confirmed activation without activating twice', async () => {
    let state: Provider['state'] = 'draft';
    let refreshUnavailable = true;
    const activate = vi.fn(() => {
      state = 'active';
      return json({ runtime_generation: { sequence: 42 } });
    });
    const current = () => activatable({ state });
    serveWizard({
      saved: current,
      endpoints: {
        [`POST /api/v1/providers/${savedProvider.id}/activate`]: activate,
        [`GET /api/v1/providers/${savedProvider.id}/models`]: () =>
          state === 'active' && refreshUnavailable
            ? problem(503, 'Refresh unavailable')
            : { items: [providerModel({ enabled: true })], provider: current() }
      }
    });
    const wizard = await openWizard();
    await wizard.save();

    await wizard.press('Activate provider');
    await eventually(() => expect(wizard.summary()).toContain('Refresh unavailable'));
    refreshUnavailable = false;
    await wizard.press('Activate provider');
    await wizard.shows('Provider activated');

    expect(activate).toHaveBeenCalledOnce();
    expect(wizard.summary()).toBeUndefined();
  });
});
