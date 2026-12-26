import { flushSync } from 'svelte';
import { beforeEach, afterEach, expect, it, vi } from 'vitest';
import type { beforeNavigate } from '$app/navigation';
import { providerKeys } from '#lib/domain/providers/api.js';
import { routeKeys } from '#lib/domain/routes/api.js';
import { unsavedChangesPrompt } from '#lib/editing/unsavedChangesPrompt.svelte.js';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { accessibleName, labelContentNameMismatches, visibleLabel } from '#test/a11y.js';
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
  const artifact = findControl(target, 'Configuration file', HTMLTextAreaElement);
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
    const field = findControl(target, 'Configuration file', HTMLTextAreaElement);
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
  expect(findControl(target, 'Native JSON').disabled).toBe(true);
  expect(findControl(target, 'LiteLLM config.yaml').disabled).toBe(true);
  setArtifact('second');
  pending.resolve(json({ digest: 'plan-digest', actions: [], blockers: [], conflicts: [] }));
  await eventually(() => expect(button('Plan')?.getAttribute('aria-disabled')).toBeNull());
  expect(findControl(target, 'Native JSON').disabled).toBe(false);
  expect(findControl(target, 'LiteLLM config.yaml').disabled).toBe(false);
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
  const artifact = findControl(target, 'Configuration file', HTMLTextAreaElement);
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

  const { target } = mountWithState(ConfigurationPanel, undefined, { attach: true });
  const uploadInput = target.querySelector('input[type="file"]') as HTMLInputElement;
  expect(uploadInput.accept).toContain('.yaml');
  expect(uploadInput.accept).toContain('.yml');

  const artifactField = findControl(target, 'Configuration file', HTMLTextAreaElement);
  artifactField.focus();
  expect(document.activeElement).toBe(artifactField);

  const yamlText = 'model_list:\n  - model_name: gpt-4o\n    litellm_params:\n      model: openai/gpt-4o\n';
  const file = new File([yamlText], 'config.yaml', { type: 'application/x-yaml' });
  Object.defineProperty(uploadInput, 'files', { value: [file], configurable: true });
  uploadInput.dispatchEvent(new Event('change', { bubbles: true }));

  await eventually(() =>
    expect(target.querySelector('[data-testid="litellm-translation-summary"]')?.textContent).toContain(
      'Translation summary · 2 providers, 2 routes mapped · 1 unsupported key skipped'
    )
  );
  const summaryCallout = target.querySelector('[data-testid="litellm-translation-summary"] .callout');
  expect(summaryCallout?.getAttribute('role')).toBe('status');
  expect(summaryCallout?.getAttribute('aria-live')).toBe('polite');
  expect(document.activeElement).toBe(artifactField);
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

  const { target } = mountWithState(ConfigurationPanel, {}, { attach: true });
  const litellmRadio = findControl(target, 'LiteLLM config.yaml');
  litellmRadio.click();
  flushSync();
  expect(litellmRadio.checked).toBe(true);
  const artifact = findControl(target, 'Configuration file', HTMLTextAreaElement);
  setFieldValue(artifact, 'model_list:\n  - model_name: [\n');
  expect(target.querySelector('[role="alert"]')).toBeNull();

  clickButton(target, 'Plan');
  await eventually(() => expect(target.querySelector('[role="alert"]')?.textContent).toContain('yaml: line 3:'));
  expect(target.querySelector('[role="alert"]')?.textContent).not.toContain('not valid JSON');
});

it('keeps the file picker keyboard-focusable when enabled, unfocusable while busy, and working for uploads', async () => {
  const pending = Promise.withResolvers<Response>();
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/configuration/plan') return pending.promise;
      return json({});
    },
    ['read', 'configure']
  );

  const { target } = mountWithState(ConfigurationPanel, {}, { attach: true });
  const trigger = target.querySelector('label.file-trigger');
  const uploadInput = trigger?.querySelector('input[type="file"]') as HTMLInputElement | null;
  expect(trigger).not.toBeNull();
  expect(uploadInput).not.toBeNull();
  expect(uploadInput!.disabled).toBe(false);

  uploadInput!.focus();
  expect(document.activeElement).toBe(uploadInput);
  expect(trigger!.contains(document.activeElement)).toBe(true);

  const artifact = findControl(target, 'Configuration file', HTMLTextAreaElement);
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
  await eventually(() => expect(uploadInput!.disabled).toBe(true));

  uploadInput!.blur();
  uploadInput!.focus();
  expect(document.activeElement).not.toBe(uploadInput);

  pending.resolve(json({ digest: 'plan-digest', actions: [], blockers: [], conflicts: [] }));
  await eventually(() => expect(uploadInput!.disabled).toBe(false));

  uploadInput!.focus();
  expect(document.activeElement).toBe(uploadInput);

  const uploadedJSON = JSON.stringify({
    api_version: 'openllmproxy.dev/config/v2',
    projects: [{ id: 'uploaded-project' }],
    providers: [],
    routes: [],
    pricing: null
  });
  const file = new File([uploadedJSON], 'config.json', { type: 'application/json' });
  Object.defineProperty(uploadInput!, 'files', { value: [file], configurable: true });
  uploadInput!.dispatchEvent(new Event('change', { bubbles: true }));

  await eventually(() => expect(target.querySelector('.file-meta')?.textContent).toContain('config.json'));
  expect(target.textContent).toContain('Replace file (.yaml, .yml, .json)');
  expect(artifact.value).toBe(uploadedJSON);
});

it('renders plain-language Import & export heading and post-import credential setup instructions', async () => {
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/configuration/plan') {
        return json({
          digest: 'digest-123',
          actions: [{ kind: 'credential', key: 'provider/openai', action: 'enroll', detail: '' }],
          blockers: [],
          conflicts: []
        });
      }
      return json({});
    },
    ['read', 'configure']
  );

  const { target } = mountWithState(ConfigurationPanel);
  expect(target.querySelector('h2')?.textContent?.trim()).toBe('Import & export');

  const field = findControl(target, 'Configuration file', HTMLTextAreaElement);
  setFieldValue(
    field,
    JSON.stringify({
      api_version: 'openllmproxy.dev/config/v2',
      projects: [],
      providers: [],
      routes: [],
      pricing: null
    })
  );
  clickButton(target, 'Plan');
  await eventually(() => expect(target.querySelector('[data-testid="plan-grant-enrollments"]')).not.toBeNull());
  expect(target.textContent).toContain('Credentials to connect after apply');
  expect(target.textContent).toContain('Digest digest-123');
});

it('pre-selects LiteLLM format when loaded with ?format=litellm', () => {
  mockPage.url = new URL('http://localhost/settings/configuration?format=litellm');
  serve(() => json({}), ['read', 'configure']);
  const { target } = mountWithState(ConfigurationPanel);
  expect(findControl(target, 'LiteLLM config.yaml', HTMLInputElement).checked).toBe(true);
  expect(findControl(target, 'Native JSON', HTMLInputElement).checked).toBe(false);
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
  const artifact = findControl(target, 'Configuration file', HTMLTextAreaElement);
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

it('resolves the configuration file input accessible name from its wrapping label without aria-label override', async () => {
  serve(() => json({}), ['read', 'configure']);

  const { target } = mountWithState(ConfigurationPanel, {}, { attach: true });
  const uploadInput = target.querySelector<HTMLInputElement>('input[type="file"]');
  expect(uploadInput).not.toBeNull();
  expect(uploadInput!.getAttribute('aria-label')).toBeNull();
  expect(visibleLabel(uploadInput!)).toBe('Choose file');
  expect(accessibleName(uploadInput!)).toBe('Choose file');
  expect(labelContentNameMismatches(target)).toEqual([]);

  const validJson = JSON.stringify({
    api_version: 'openllmproxy.dev/config/v2',
    projects: [],
    providers: [],
    routes: [],
    pricing: null
  });
  const file = new File([validJson], 'config.json', { type: 'application/json' });
  Object.defineProperty(uploadInput!, 'files', { value: [file], configurable: true });
  uploadInput!.dispatchEvent(new Event('change', { bubbles: true }));

  await eventually(() => expect(visibleLabel(uploadInput!)).toBe('Replace file (.yaml, .yml, .json)'));
  expect(uploadInput!.getAttribute('aria-label')).toBeNull();
  expect(accessibleName(uploadInput!)).toBe('Replace file (.yaml, .yml, .json)');
  expect(labelContentNameMismatches(target)).toEqual([]);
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

  const artifact = findControl(target, 'Configuration file', HTMLTextAreaElement);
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

  const artifact = findControl(target, 'Configuration file', HTMLTextAreaElement);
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

it('links artifact JSON and binding parse errors to their inputs without duplicate banners', () => {
  serve(() => json({}), ['read', 'configure']);
  const { target } = mountWithState(ConfigurationPanel);

  const artifact = findControl(target, 'Configuration file', HTMLTextAreaElement);
  setFieldValue(artifact, '{invalid');

  expect(artifact.getAttribute('aria-invalid')).toBe('true');
  const artifactAlertId = artifact.getAttribute('aria-describedby')?.split(' ').find(Boolean);
  expect(artifactAlertId).toBeTruthy();
  const artifactAlert = artifactAlertId ? target.querySelector<HTMLElement>(`#${CSS.escape(artifactAlertId)}`) : null;
  expect(artifactAlert?.getAttribute('role')).toBe('alert');
  expect(artifactAlert?.textContent).toContain('not valid JSON');
  expect(target.querySelector('[role="alert"]:not(.field-error)')).toBeNull();

  setFieldValue(
    artifact,
    JSON.stringify({
      api_version: 'openllmproxy.dev/config/v2',
      projects: [],
      providers: [],
      routes: [],
      pricing: null,
      code: { pools: [], routes: [] }
    })
  );
  expect(artifact.getAttribute('aria-invalid')).toBeNull();

  const external = findControl(target, 'External credential bindings', HTMLTextAreaElement);
  const code = findControl(target, 'Code destination bindings', HTMLTextAreaElement);
  setFieldValue(external, '{"provider/primary":{"store":"invalid"}}');
  setFieldValue(code, '{"credentials": 42}');

  clickButton(target, 'Plan');

  for (const field of [external, code]) {
    expect(field.getAttribute('aria-invalid')).toBe('true');
    const describedByIds = field.getAttribute('aria-describedby')?.split(' ').filter(Boolean) ?? [];
    const alert = describedByIds
      .map((id) => target.querySelector<HTMLElement>(`#${CSS.escape(id)}`))
      .find((el) => el?.getAttribute('role') === 'alert');
    expect(alert).not.toBeUndefined();
    expect(alert?.textContent?.trim()).toBeTruthy();
  }
  expect(target.querySelector('[role="alert"]:not(.field-error)')).toBeNull();
  setFieldValue(code, '{}');
  expect(code.getAttribute('aria-invalid')).toBeNull();
});

it('selects Portkey config.json from ?format=portkey, preserves format on .json upload, and flows into Plan', async () => {
  mockPage.url = new URL('http://localhost/settings/configuration?format=portkey');
  const translatedDocument = {
    api_version: 'openllmproxy.dev/config/v2',
    projects: [],
    providers: [{ name: 'openai' }],
    routes: [{ slug: 'gpt-4o' }],
    pricing: null
  };
  let receivedJSON = '';
  let plannedBody: unknown = null;
  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/configuration/import/portkey') {
        const body = (await request.json()) as { json: string };
        receivedJSON = body.json;
        return json({
          document: translatedDocument,
          required_credentials: [
            { credential_ref: 'openai/primary', provider: 'openai', inline_secret_stripped: true }
          ],
          warnings: [{ path: 'cache', code: 'unsupported_key', message: 'cache is not imported by OpenLLMProxy.' }]
        });
      }
      if (path === '/api/v1/configuration/plan') {
        plannedBody = await request.json();
        return json({
          digest: 'portkey-plan-digest',
          actions: [{ kind: 'provider', key: 'provider/openai', action: 'create', detail: '' }],
          blockers: [],
          conflicts: []
        });
      }
      return json({});
    },
    ['read', 'configure']
  );

  const { target } = mountWithState(ConfigurationPanel, undefined, { attach: true });
  const portkeyRadio = findControl(target, 'Portkey config.json', HTMLInputElement);
  expect(portkeyRadio.checked).toBe(true);

  const portkeyJSON = JSON.stringify({
    provider: 'openai',
    api_key: 'sk-inline',
    override_params: { model: 'gpt-4o' },
    cache: { mode: 'semantic' }
  });
  const uploadInput = target.querySelector('input[type="file"]') as HTMLInputElement;
  const file = new File([portkeyJSON], 'portkey-config.json', { type: 'application/json' });
  Object.defineProperty(uploadInput, 'files', { value: [file], configurable: true });
  uploadInput.dispatchEvent(new Event('change', { bubbles: true }));

  await eventually(() =>
    expect(target.querySelector('[data-testid="litellm-translation-summary"]')?.textContent).toContain(
      'Translation summary · 1 provider, 1 route mapped · 1 unsupported key skipped'
    )
  );
  expect(portkeyRadio.checked).toBe(true);
  expect(receivedJSON).toBe(portkeyJSON);

  const secretInput = target.querySelector<HTMLInputElement>('#secret-openai\\/primary');
  expect(secretInput).not.toBeNull();
  setFieldValue(secretInput!, 'sk-live-bound-key');

  clickButton(target, 'Plan');
  await eventually(() => expect(target.querySelector('[data-testid="promotion-plan"]')).not.toBeNull());
  expect(plannedBody).toMatchObject({
    document: translatedDocument,
    secret_bindings: { 'openai/primary': 'sk-live-bound-key' }
  });
});
