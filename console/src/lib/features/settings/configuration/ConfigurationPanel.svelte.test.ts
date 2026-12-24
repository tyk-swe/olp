import { afterEach, expect, it, vi } from 'vitest';
import type { beforeNavigate } from '$app/navigation';
import { providerKeys } from '#lib/domain/providers/api.js';
import { routeKeys } from '#lib/domain/routes/api.js';
import { unsavedChangesPrompt } from '#lib/editing/unsavedChangesPrompt.svelte.js';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';

type BeforeNavigate = Parameters<Parameters<typeof beforeNavigate>[0]>[0];
const navGuards = vi.hoisted(() => [] as ((event: BeforeNavigate) => void)[]);
vi.mock('$app/navigation', () => ({
  beforeNavigate: (guard: (event: BeforeNavigate) => void) => navGuards.push(guard),
  goto: vi.fn(() => Promise.resolve())
}));

const { default: ConfigurationPanel } = await import('./ConfigurationPanel.svelte');

afterEach(() => {
  unsavedChangesPrompt.current?.finish(false);
  navGuards.length = 0;
});

function attemptNavigation(to: string) {
  const cancel = vi.fn();
  const event = {
    type: 'link',
    shallow: false,
    from: { url: new URL('/settings', 'http://console.test') },
    to: { url: new URL(to, 'http://console.test') },
    cancel
  } as unknown as BeforeNavigate;
  navGuards.forEach((guard) => guard(event));
  return cancel;
}

it('retires the ready plan when external credential bindings change', async () => {
  const plans = vi.fn<(request: Request) => void>();
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/configuration/plan') {
        plans(request);
        return json({ digest: 'plan-digest', actions: [], blockers: [], conflicts: [] });
      }
      return json({});
    },
    ['read', 'configure']
  );
  const { target } = mountWithState(ConfigurationPanel);
  const button = (name: string) => findButton(target, name);
  const click = (name: string) => clickButton(target, name);
  const artifact = findControl(target, 'Artifact', HTMLTextAreaElement);
  setFieldValue(
    artifact,
    JSON.stringify({
      api_version: 'openllmproxy.dev/config/v2',
      projects: [],
      providers: [],
      routes: [],
      pricing: null
    })
  );
  click('Plan');
  await eventually(() => expect(target.querySelector('[data-testid="promotion-plan"]')).not.toBeNull());
  await eventually(() => expect(button('Apply')).toBeDefined());
  const external = findControl(target, 'External credential bindings', HTMLTextAreaElement);
  setFieldValue(
    external,
    '{"provider/primary":{"store":"gcp","secret_id":"projects/project/secrets/provider","version":"1"}}'
  );
  expect(target.querySelector('[data-testid="promotion-plan"]')).toBeNull();
  expect(button('Apply')).toBeUndefined();
  click('Plan');
  await eventually(() => expect(plans).toHaveBeenCalledTimes(2));
  await eventually(() => expect(target.querySelector('[data-testid="promotion-plan"]')).not.toBeNull());
  await eventually(() => expect(button('Apply')).toBeDefined());
});

it('ignores a deferred plan result after the artifact changed', async () => {
  const pending = Promise.withResolvers<Response>();
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/configuration/plan') return pending.promise;
      return json({});
    },
    ['read', 'configure']
  );
  const { target } = mountWithState(ConfigurationPanel);
  const button = (name: string) => findButton(target, name);
  const click = (name: string) => clickButton(target, name);
  const setArtifact = (id: string) => {
    const field = findControl(target, 'Artifact', HTMLTextAreaElement);
    setFieldValue(
      field,
      JSON.stringify({
        api_version: 'openllmproxy.dev/config/v2',
        projects: [{ id }],
        providers: [],
        routes: [],
        pricing: null
      })
    );
  };
  setArtifact('first');
  click('Plan');
  await eventually(() => expect(button('Plan')?.getAttribute('aria-disabled')).toBe('true'));
  setArtifact('second');
  pending.resolve(json({ digest: 'plan-digest', actions: [], blockers: [], conflicts: [] }));
  await eventually(() => expect(button('Plan')?.getAttribute('aria-disabled')).toBeNull());
  expect(target.querySelector('[data-testid="promotion-plan"]')).toBeNull();
  expect(button('Apply')).toBeUndefined();
});

it('keeps Apply and Plan disabled until a conflict refresh finishes', async () => {
  const refresh = Promise.withResolvers<Response>();
  const planResponse = (digest: string) => json({ digest, actions: [], blockers: [], conflicts: [] });
  const plans = vi.fn(() => refresh.promise).mockResolvedValueOnce(planResponse('initial'));
  const applies = vi.fn(() => json({ title: 'Conflict', status: 409 }, 409));
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/configuration/plan') return plans();
      if (path === '/api/v1/configuration/apply') return applies();
      return json({});
    },
    ['read', 'configure']
  );
  const { target } = mountWithState(ConfigurationPanel);
  const button = (name: string) =>
    [...target.querySelectorAll('button')].find((item) => item.textContent?.trim().startsWith(name));
  const artifact = findControl(target, 'Artifact', HTMLTextAreaElement);
  setFieldValue(
    artifact,
    JSON.stringify({
      api_version: 'openllmproxy.dev/config/v2',
      projects: [],
      providers: [],
      routes: [],
      pricing: null
    })
  );
  button('Plan')?.click();
  await eventually(() => expect(button('Apply')?.disabled).toBe(false));
  button('Apply')?.click();
  await eventually(() => expect(plans).toHaveBeenCalledTimes(2));
  expect(button('Apply')?.getAttribute('aria-disabled')).toBe('true');
  expect(button('Plan')?.disabled).toBe(true);
  expect(applies).toHaveBeenCalledOnce();
  refresh.resolve(planResponse('refreshed'));
  await eventually(() => expect(button('Apply')?.getAttribute('aria-disabled')).toBeNull());
  expect(target.textContent).toContain('Digest refreshed');
  expect(target.querySelector('[role="alert"]')?.textContent).toBe('Conflict');
});

it('translates an uploaded LiteLLM config.yaml, shows warnings, and flows into Plan with required credentials', async () => {
  const translatedDocument = {
    api_version: 'openllmproxy.dev/config/v2',
    projects: [],
    providers: [{ name: 'openai' }, { name: 'anthropic' }],
    routes: [{ slug: 'gpt-4o' }, { slug: 'claude-3-5-sonnet' }],
    pricing: null
  };
  let receivedYAML = '';
  let plannedBody: unknown = null;
  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/configuration/import/litellm') {
        const body = (await request.json()) as { yaml: string };
        receivedYAML = body.yaml;
        return json({
          document: translatedDocument,
          required_credentials: [
            {
              credential_ref: 'openai/primary',
              provider: 'openai',
              source_env: 'OPENAI_API_KEY',
              inline_secret_stripped: false
            },
            {
              credential_ref: 'anthropic/primary',
              provider: 'anthropic',
              source_env: 'ANTHROPIC_API_KEY',
              inline_secret_stripped: false
            }
          ],
          warnings: [
            {
              path: 'general_settings.master_key',
              code: 'unsupported_key',
              message: 'general_settings.master_key is not imported; configure API keys in OpenLLMProxy.'
            }
          ]
        });
      }
      if (path === '/api/v1/configuration/plan') {
        plannedBody = await request.json();
        return json({
          digest: '8f3a2c914e10',
          actions: [
            { kind: 'provider', key: 'provider/openai', action: 'create', detail: '' },
            { kind: 'route', key: 'route/gpt-4o', action: 'create', detail: '' }
          ],
          blockers: [
            { kind: 'credential', key: 'openai/primary', action: 'blocker', detail: 'secret_binding_required' },
            { kind: 'credential', key: 'anthropic/primary', action: 'blocker', detail: 'secret_binding_required' }
          ],
          conflicts: []
        });
      }
      return json({});
    },
    ['read', 'configure']
  );

  const { target } = mountWithState(ConfigurationPanel);
  const uploadInput = target.querySelector('input[type="file"]') as HTMLInputElement;
  expect(uploadInput.accept).toContain('.yaml');
  expect(uploadInput.accept).toContain('.yml');

  const yamlText = 'model_list:\n  - model_name: gpt-4o\n    litellm_params:\n      model: openai/gpt-4o\n';
  const file = new File([yamlText], 'config.yaml', { type: 'application/x-yaml' });
  Object.defineProperty(uploadInput, 'files', { value: [file], configurable: true });
  uploadInput.dispatchEvent(new Event('change', { bubbles: true }));

  await eventually(() =>
    expect(target.querySelector('[data-testid="litellm-translation-summary"]')?.textContent).toContain(
      'Translation summary · 2 providers, 2 routes mapped · 1 unsupported key skipped'
    )
  );
  expect(receivedYAML).toBe(yamlText);
  expect(target.querySelector('[data-testid="litellm-warnings"]')?.textContent).toContain(
    'general_settings.master_key'
  );

  clickButton(target, 'Plan');
  await eventually(() => expect(target.querySelector('[data-testid="promotion-plan"]')).not.toBeNull());
  expect(plannedBody).toMatchObject({ document: translatedDocument });
  expect(target.querySelector('#secret-openai\\/primary')).not.toBeNull();
  expect(target.querySelector('#secret-anthropic\\/primary')).not.toBeNull();
});

it('shows server YAML syntax error with line context instead of invalid JSON in LiteLLM mode', async () => {
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/configuration/import/litellm') {
        return json(
          { title: 'Validation failed', status: 422, detail: 'yaml: line 3: did not find expected node content' },
          422
        );
      }
      return json({});
    },
    ['read', 'configure']
  );

  const { target } = mountWithState(ConfigurationPanel);
  clickButton(target, 'LiteLLM config.yaml');
  const artifact = findControl(target, 'Artifact', HTMLTextAreaElement);
  setFieldValue(artifact, 'model_list:\n  - model_name: [\n');
  expect(target.querySelector('[role="alert"]')).toBeNull();

  clickButton(target, 'Plan');
  await eventually(() => expect(target.querySelector('[role="alert"]')?.textContent).toContain('yaml: line 3:'));
  expect(target.querySelector('[role="alert"]')?.textContent).not.toContain('not valid JSON');
});

it('invalidates cached provider and route queries after applyConfiguration succeeds while skipping static metadata', async () => {
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/configuration/plan') {
        return json({ digest: 'plan-digest', actions: [], blockers: [], conflicts: [] });
      }
      if (path === '/api/v1/configuration/apply') {
        return json({ digest: 'applied-digest', actions: [], blockers: [], conflicts: [] });
      }
      return json({});
    },
    ['read', 'configure']
  );

  const { target, client } = mountWithState(ConfigurationPanel);
  client.setQueryData(providerKeys.all(), [{ id: 'stale-provider' }]);
  client.setQueryData(routeKeys.all(), [{ id: 'stale-route' }]);
  client.setQueryData(providerKeys.kinds(), [{ kind: 'openai' }]);
  client.setQueryData(routeKeys.dialects(), [{ id: 'openai' }]);

  const artifact = findControl(target, 'Artifact', HTMLTextAreaElement);
  setFieldValue(
    artifact,
    JSON.stringify({
      api_version: 'openllmproxy.dev/config/v2',
      projects: [],
      providers: [],
      routes: [],
      pricing: null
    })
  );

  clickButton(target, 'Plan');
  await eventually(() => expect(findButton(target, 'Apply')).toBeDefined());
  clickButton(target, 'Apply');
  await eventually(() => expect(target.querySelector('[data-testid="apply-result"]')).not.toBeNull());

  expect(client.getQueryState(providerKeys.all())?.isInvalidated).toBe(true);
  expect(client.getQueryState(routeKeys.all())?.isInvalidated).toBe(true);
  expect(client.getQueryState(providerKeys.kinds())?.isInvalidated).toBe(false);
  expect(client.getQueryState(routeKeys.dialects())?.isInvalidated).toBe(false);

  // Dirty state resets after applyConfiguration succeeds so navigation is no longer blocked
  const afterApplyCancel = attemptNavigation('/providers');
  expect(afterApplyCancel).not.toHaveBeenCalled();
  expect(unsavedChangesPrompt.current).toBeNull();
});

it('guards navigation when an unapplied artifact or binding is present', () => {
  serve(() => json({}), ['read', 'configure']);
  const { target } = mountWithState(ConfigurationPanel);

  // Clean initially
  expect(attemptNavigation('/providers')).not.toHaveBeenCalled();

  const artifact = findControl(target, 'Artifact', HTMLTextAreaElement);
  setFieldValue(
    artifact,
    JSON.stringify({
      api_version: 'openllmproxy.dev/config/v2',
      projects: [],
      providers: [],
      routes: [],
      pricing: null
    })
  );

  const cancel = attemptNavigation('/providers');
  expect(cancel).toHaveBeenCalledOnce();
  expect(unsavedChangesPrompt.current?.title).toBe('Discard unsaved changes?');
  unsavedChangesPrompt.current!.finish(false);
});
