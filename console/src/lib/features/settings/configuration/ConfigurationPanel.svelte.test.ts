import { expect, it, vi } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { accessibleName, labelContentNameMismatches, visibleLabel } from '#test/a11y.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import ConfigurationPanel from './ConfigurationPanel.svelte';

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

  await eventually(() => expect(target.textContent).toContain('config.json'));
  expect(target.textContent).toContain('Replace file (.yaml, .yml, .json)');
  expect(artifact.value).toBe(uploadedJSON);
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
