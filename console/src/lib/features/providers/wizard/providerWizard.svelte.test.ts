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
    [`GET /api/v1/providers/${savedProvider.id}/models`]: () => ({ items: [], provider: saved() }),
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
    async selectProfile(value = 'compatible-chat@1') {
      const select = findControl(target, 'API profile', HTMLSelectElement);
      await eventually(() => expect([...select.options].some((option) => option.value === value)).toBe(true));
      setFieldValue(select, value);
    },
    async fill(credential = 'secret') {
      wizard.type('Provider name', 'Service');
      wizard.type('Endpoint', 'https://example.test/v1');
      wizard.type('Credential', credential);
      await wizard.selectProfile();
    },
    async save() {
      await wizard.fill();
      submitForm(target);
      await wizard.shows('Discover upstream models');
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

    submitForm(wizard.target);

    await eventually(() => expect(document.activeElement).toBe(wizard.field('Provider name')));
    expect(reportedError(wizard.field('Provider name'))).toBe('Enter a provider name.');
    expect(reportedError(wizard.field('Endpoint'))).toBe('Enter the endpoint.');
    expect(reportedError(wizard.field('Credential'))).toBe('Enter the credential.');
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

  it('saves the connection, tests it and discards the pasted credential', async () => {
    const { create, probe } = serveWizard();
    const wizard = await openWizard();

    await wizard.save();

    expect(await create.mock.calls[0][0].clone().json()).toMatchObject({
      name: 'Service',
      credential: 'secret',
      configuration: { kind: 'openai_compatible', endpoint: 'https://example.test/v1', auth_mode: 'api_key' }
    });
    expect(probe).toHaveBeenCalledOnce();
    expect(wizard.step()).toContain('Models and capabilities');
    await wizard.press('Back');
    expect(wizard.field('Provider name').value).toBe('Service');
    expect(wizard.field('Credential').value).toBe('');
  });

  it('signs in upstream before it tests a connection that needs a grant', async () => {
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
    await wizard.selectProfile();

    submitForm(wizard.target);

    await wizard.shows('Sign in upstream');
    expect(probe).not.toHaveBeenCalled();
    wizard.type('Paste back the callback URL or code the upstream returned', 'returned-code');
    await wizard.press('Continue');
    await wizard.shows('Discover upstream models');
    expect(startSignIn).toHaveBeenCalledOnce();
    expect(continueSignIn).toHaveBeenCalledOnce();
    expect(probe).toHaveBeenCalledOnce();
  });

  it('retries a failed connection test without creating the saved provider again', async () => {
    const probe = vi.fn(() => probeResponse(true)).mockReturnValueOnce(probeResponse(false));
    const { create } = serveWizard({ probe });
    const wizard = await openWizard();
    await wizard.fill();

    submitForm(wizard.target);
    await eventually(() => expect(wizard.summary()).toBe('Connection failed'));
    expect(wizard.step()).toContain('Connection');
    expect(wizard.field('Credential').value).toBe('');
    submitForm(wizard.target);
    await wizard.shows('Discover upstream models');

    expect(create).toHaveBeenCalledOnce();
    expect(probe).toHaveBeenCalledTimes(2);
    expect(wizard.summary()).toBeUndefined();
  });

  it('retries an uncertain save with the original values and request identity', async () => {
    const { create } = serveWizard();
    create.mockResolvedValueOnce(problem(503, 'Unavailable'));
    const wizard = await openWizard();
    await wizard.fill();

    submitForm(wizard.target);
    await eventually(() => expect(wizard.summary()).toBe('Unavailable'));
    wizard.type('Provider name', 'Edited');
    submitForm(wizard.target);
    await eventually(() => expect(wizard.summary()).toContain('Retry its original fields'));
    expect(create).toHaveBeenCalledOnce();

    wizard.type('Provider name', 'Service');
    submitForm(wizard.target);
    await wizard.shows('Discover upstream models');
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
    await wizard.shows('Discover upstream models');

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
    wizard.type('Credential', 'secret');
    submitForm(wizard.target);
    await wizard.press('Continue to activation');
    await wizard.press('Activate provider');
    await wizard.shows('Now build a stable route slug.');
    expect(confirm).not.toHaveBeenCalled();

    await wizard.press('Add another connection');

    await eventually(() => expect(wizard.field('Provider name').value).toBe(''));
    expect(wizard.field('Endpoint').value).toBe('');
    expect(wizard.field('Credential').value).toBe('');
    expect(wizard.step()).toContain('Connection');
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

    await wizard.press('Discover upstream models');
    await eventually(() => expect(wizard.summary()).toContain('Use the manual identifier fallback'));
    await wizard.press('Add identifiers for review');
    const identifiers = wizard.textarea('Upstream model identifiers');
    await eventually(() => expect(reportedError(identifiers)).toBe('Enter at least one upstream model identifier.'));
    await eventually(() => expect(document.activeElement).toBe(identifiers));
    expect(discovery).toHaveBeenCalledOnce();
    setFieldValue(identifiers, 'model-a\nmodel-b');
    await wizard.press('Add identifiers for review');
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
    const wizard = await openWizard({
      configureClient: (client) => client.setDefaultOptions({ queries: { retry: false } })
    });
    await wizard.save();
    const identifiers = wizard.textarea('Upstream model identifiers');
    setFieldValue(identifiers, 'model-a');
    await wizard.press('Discover upstream models');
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

    await wizard.shows('No models to review');
    expect(wizard.summary()).toContain('Use the manual identifier fallback');
    expect(identifiers.value).toBe('model-a');
    await wizard.press('Add identifiers for review');
    await eventually(() => expect(identifiers.value).toBe(''));
    expect(discovery.mock.calls[1][0].headers.get('If-Match')).toBe(`"${discovered.etag}"`);

    function willNotWrite() {
      for (const name of ['Discover upstream models', 'Add identifiers for review']) {
        const button = findButton(wizard.target, name);
        expect(button?.disabled).toBe(true);
        button?.click();
      }
      expect(discovery).toHaveBeenCalledOnce();
    }
  });

  it('retries an uncertain activation before allowing connection changes', async () => {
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
    await wizard.press('Continue to activation');

    await wizard.press('Activate provider');
    await eventually(() => expect(wizard.summary()).toBe('Unavailable'));
    await wizard.press('Back');
    await eventually(() => expect(wizard.summary()).toContain('Activation may already have committed'));
    expect(wizard.step()).toContain('Activation');
    await wizard.press('Activate provider');
    await wizard.shows('Now build a stable route slug.');

    const [first, second] = requestIds(activate);
    expect(first).toBeTruthy();
    expect(second).toBe(first);
    expect(wizard.target.textContent).toContain('runtime generation 42');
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
            : { items: [], provider: current() }
      }
    });
    const wizard = await openWizard();
    await wizard.save();
    await wizard.press('Continue to activation');

    await wizard.press('Activate provider');
    await eventually(() => expect(wizard.summary()).toContain('Refresh unavailable'));
    refreshUnavailable = false;
    await wizard.press('Activate provider');
    await wizard.shows('Now build a stable route slug.');

    expect(activate).toHaveBeenCalledOnce();
    expect(wizard.summary()).toBeUndefined();
  });

  it.each(['available', 'unavailable'])(
    'confirms discard before activation when inventory refresh is %s',
    async (refresh) => {
      const confirm = vi.fn<() => boolean>().mockReturnValueOnce(false).mockReturnValue(true);
      vi.stubGlobal('confirm', confirm);
      let state: Provider['state'] = 'draft';
      let refreshAvailable = refresh === 'available';
      const unary = { operation: 'generation', surface: 'openai', mode: 'unary' };
      const items = [
        providerModel({ id: 'ready', enabled: true, capabilities: [{ ...unary, source: 'certified' }] }),
        providerModel({ id: 'candidate', display_name: 'Pending candidate' })
      ];
      const activate = vi
        .fn(() => {
          state = 'active';
          return json({ runtime_generation: { sequence: 5 } });
        })
        .mockReturnValueOnce(problem(422, 'Activation refused'));
      serveWizard({
        endpoints: {
          'GET /api/v1/provider-kinds/openai_compatible/capabilities': { capabilities: [unary] },
          [`GET /api/v1/providers/${savedProvider.id}/models`]: () =>
            state === 'active' && !refreshAvailable
              ? problem(503, 'Inventory unavailable')
              : { items, provider: activatable({ state, model_count: items.length }) },
          [`POST /api/v1/providers/${savedProvider.id}/activate`]: activate
        }
      });
      const wizard = await openWizard();
      await wizard.save();
      const candidate = () =>
        [...wizard.target.querySelectorAll('tbody tr')].find((row) => row.textContent?.includes('Pending candidate'))!;
      const eligible = () => findControl(candidate(), 'Eligible for routes');
      await eventually(() => expect(findButton(candidate(), 'Add capability')?.disabled).toBe(false));
      clickButton(candidate(), 'Add capability');
      eligible().click();
      flushSync();

      await wizard.press('Continue to activation');
      await wizard.press('Activate provider');
      expect(confirm).toHaveBeenCalledWith('Discard unsaved changes?');
      expect(activate).not.toHaveBeenCalled();
      await wizard.press('Back');
      expect(eligible().checked).toBe(true);
      expect(candidate().querySelector('option[value="unary"]')?.closest('select')?.value).toBe('unary');

      await wizard.press('Continue to activation');
      await wizard.press('Activate provider');
      await eventually(() => expect(wizard.summary()).toBe('Activation refused'));
      await wizard.press('Back');
      expect(eligible().checked).toBe(true);

      await wizard.press('Continue to activation');
      await wizard.press('Activate provider');
      if (!refreshAvailable) {
        await eventually(() => expect(wizard.summary()).toContain('Inventory unavailable'));
        refreshAvailable = true;
        await wizard.press('Activate provider');
      }
      await wizard.shows('Now build a stable route slug.');
      expect(confirm).toHaveBeenCalledTimes(3);
      expect(activate).toHaveBeenCalledTimes(2);
    }
  );
});
