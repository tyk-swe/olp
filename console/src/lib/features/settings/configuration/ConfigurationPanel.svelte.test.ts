import { beforeEach, expect, it, vi } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import ConfigurationPanel from './ConfigurationPanel.svelte';

const mockPage = vi.hoisted(() => ({ url: new URL('http://localhost/settings/configuration') }));
vi.mock('$app/state', () => ({ page: mockPage }));

beforeEach(() => {
  mockPage.url = new URL('http://localhost/settings/configuration');
});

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

it('pre-selects LiteLLM format when loaded with ?format=litellm', () => {
  mockPage.url = new URL('http://localhost/settings/configuration?format=litellm');
  serve(() => json({}), ['read', 'configure']);
  const { target } = mountWithState(ConfigurationPanel);
  expect(findButton(target, 'LiteLLM config.yaml')?.getAttribute('aria-pressed')).toBe('true');
  expect(findButton(target, 'Native JSON')?.getAttribute('aria-pressed')).toBe('false');
});

it('renders guided required_credentials inputs before Plan, keeps advanced bindings collapsed by default, and renders role-gated post-apply handoff links', async () => {
  const translatedDocument = {
    api_version: 'openllmproxy.dev/config/v2',
    projects: [],
    providers: [{ name: 'openai' }, { name: 'anthropic' }],
    routes: [{ slug: 'gpt-4o' }, { slug: 'claude-3-5-sonnet' }, { slug: 'fallback' }],
    pricing: null
  };
  let plannedBody: unknown = null;
  const appliedPlan = {
    digest: 'staged-digest',
    actions: [
      { kind: 'provider', key: 'openai', action: 'create', detail: 'draft' },
      { kind: 'provider', key: 'anthropic', action: 'create', detail: 'draft' },
      { kind: 'route', key: 'gpt-4o', action: 'stage', detail: '' },
      { kind: 'route', key: 'claude-3-5-sonnet', action: 'stage', detail: '' },
      { kind: 'route', key: 'fallback', action: 'stage', detail: '' }
    ],
    blockers: [],
    conflicts: []
  };
  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/configuration/import/litellm') {
        return json({
          document: translatedDocument,
          required_credentials: [
            {
              credential_ref: 'openai/primary',
              provider: 'openai',
              source_env: 'OPENAI_API_KEY',
              inline_secret_stripped: false
            },
            { credential_ref: 'anthropic/primary', provider: 'anthropic', inline_secret_stripped: true }
          ],
          warnings: []
        });
      }
      if (path === '/api/v1/configuration/plan') {
        plannedBody = await request.json();
        return json(appliedPlan);
      }
      if (path === '/api/v1/configuration/apply') {
        return json(appliedPlan);
      }
      return json({});
    },
    ['read', 'configure', 'keys', 'playground']
  );

  const { target } = mountWithState(ConfigurationPanel);
  const uploadInput = target.querySelector('input[type="file"]') as HTMLInputElement;
  const file = new File(['model_list: []\n'], 'config.yaml', { type: 'application/x-yaml' });
  Object.defineProperty(uploadInput, 'files', { value: [file], configurable: true });
  uploadInput.dispatchEvent(new Event('change', { bubbles: true }));

  await eventually(() => expect(target.querySelector('[data-testid="litellm-required-credentials"]')).not.toBeNull());
  const credentialsSection = target.querySelector('[data-testid="litellm-required-credentials"]')!;
  expect(credentialsSection.textContent).toContain('openai/primary');
  expect(credentialsSection.textContent).toContain('openai');
  expect(credentialsSection.textContent).toContain('From OPENAI_API_KEY');
  expect(credentialsSection.textContent).toContain('anthropic/primary');
  expect(credentialsSection.textContent).toContain('Inline secret stripped during translation');

  const details = target.querySelector('details.advanced') as HTMLDetailsElement;
  expect(details).not.toBeNull();
  expect(details.open).toBe(false);

  const openaiSecret = target.querySelector('#secret-openai\\/primary') as HTMLInputElement;
  const anthropicSecret = target.querySelector('#secret-anthropic\\/primary') as HTMLInputElement;
  setFieldValue(openaiSecret, 'sk-openai-test');
  setFieldValue(anthropicSecret, 'sk-anthropic-test');

  // Entering an invalid external binding expands the advanced disclosure automatically.
  const external = findControl(target, 'External credential bindings', HTMLTextAreaElement);
  setFieldValue(external, '{not-json');
  await eventually(() => expect(details.open).toBe(true));
  setFieldValue(external, '');

  clickButton(target, 'Plan');
  await eventually(() => expect(findButton(target, 'Apply')).toBeDefined());
  expect(plannedBody).toMatchObject({
    document: translatedDocument,
    secret_bindings: { 'openai/primary': 'sk-openai-test', 'anthropic/primary': 'sk-anthropic-test' }
  });

  clickButton(target, 'Apply');
  await eventually(() => expect(target.querySelector('[data-testid="apply-handoff"]')).not.toBeNull());
  const handoff = target.querySelector('[data-testid="apply-handoff"]')!;
  expect(handoff.textContent).toContain('Configuration staged');
  expect(handoff.textContent).toContain(
    '2 providers configured and 3 routes saved as unpublished drafts. Review and publish your route drafts to start serving traffic.'
  );
  expect(handoff.querySelector('a[href$="/routes"]')?.textContent?.trim()).toBe('Review route drafts');
  expect(handoff.querySelector('a[href$="/providers"]')?.textContent?.trim()).toBe('View providers');
  expect(handoff.querySelector('a[href$="/keys/new"]')?.textContent?.trim()).toBe('Create API key');
  expect(handoff.querySelector('a[href$="/playground"]')?.textContent?.trim()).toBe('Open Playground');
});

it('omits Create API key and Open Playground from the apply handoff when the user lacks those permissions', async () => {
  const planResponse = {
    digest: 'staged-digest',
    actions: [
      { kind: 'provider', key: 'openai', action: 'create', detail: 'draft' },
      { kind: 'route', key: 'gpt-4o', action: 'stage', detail: '' }
    ],
    blockers: [],
    conflicts: []
  };
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/configuration/plan' || path === '/api/v1/configuration/apply') {
        return json(planResponse);
      }
      return json({});
    },
    ['read', 'configure']
  );

  const { target } = mountWithState(ConfigurationPanel);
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
  await eventually(() => expect(target.querySelector('[data-testid="apply-handoff"]')).not.toBeNull());

  const handoff = target.querySelector('[data-testid="apply-handoff"]')!;
  expect(handoff.querySelector('a[href$="/routes"]')).not.toBeNull();
  expect(handoff.querySelector('a[href$="/providers"]')).not.toBeNull();
  expect(handoff.querySelector('a[href$="/keys/new"]')).toBeNull();
  expect(handoff.querySelector('a[href$="/playground"]')).toBeNull();
});
