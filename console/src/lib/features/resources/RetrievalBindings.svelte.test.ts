import { flushSync } from 'svelte';
import { expect, it } from 'vitest';
import type { ManagementOperation } from '#lib/management/requirements.js';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import {
  clickButton,
  findButton,
  findControl,
  mountWithState,
  reportedError,
  setFieldValue,
  submitForm
} from '#test/mount.js';
import RetrievalBindings from './RetrievalBindings.svelte';

function mountBindings(
  handler: (request: Request) => Response | Promise<Response>,
  operations: readonly ManagementOperation[] = ['read', 'configure']
) {
  serve(handler, operations);
  const { target } = mountWithState(RetrievalBindings, undefined, { attach: true });
  const button = (label: string) => findButton(target, label);
  const fieldByLabel = <T extends HTMLInputElement | HTMLTextAreaElement>(labelPrefix: string) => {
    const label = [...target.querySelectorAll('label')].find((item) =>
      item.textContent?.trim().startsWith(labelPrefix)
    );
    const control = label?.control;
    expect(control).toBeDefined();
    return control as T;
  };
  return { target, button, fieldByLabel };
}

it('reports a refused value at the input the server names', async () => {
  const { target, button, fieldByLabel } = mountBindings((request) =>
    request.method === 'GET'
      ? json({ items: [], next_cursor: null })
      : json(
          {
            title: 'Invalid request',
            status: 422,
            errors: { target_id: [{ code: 'invalid', message: 'Choose one route target.' }] }
          },
          422
        )
  );

  await eventually(() => expect(target.textContent).toContain('No retrieval bindings'));
  button('Add binding')?.click();
  flushSync();
  submitForm(target);

  await eventually(() => expect(reportedError(fieldByLabel('Target ID'))).toBe('Choose one route target.'));
  expect(target.querySelector('[role="alert"]:not(.field-error)')).toBeNull();
});

it('builds structured field mappings, enforces Azure required fields, and opens Edit as JSON on field errors', async () => {
  let submittedBody: Record<string, unknown> | undefined;
  const { target, button } = mountBindings(async (request) => {
    const path = new URL(request.url).pathname;
    if (request.method === 'GET' && path === '/api/v1/retrieval-bindings') {
      return json({ items: [], next_cursor: null });
    }
    if (request.method === 'GET') {
      return json({ items: [] });
    }
    submittedBody = (await request.json()) as Record<string, unknown>;
    return json({
      id: 'rb-1',
      revision_id: 'rev-1',
      project_id: 'proj-1',
      name: 'Docs search',
      route: 'docs',
      target_id: 'target-1',
      backend: 'azure_ai_search',
      backend_resource: 'docs-index',
      enabled: true,
      fields: submittedBody.fields,
      key_grants: [],
      etag: 'etag-1'
    });
  });

  await eventually(() => expect(target.textContent).toContain('No retrieval bindings'));
  button('Add binding')?.click();
  flushSync();

  const textInput = findControl(target, 'Text field');
  const idInput = findControl(target, 'ID field');
  expect(textInput.required).toBe(false);
  expect(idInput.required).toBe(false);

  const backendSelect = findControl(target, 'Backend', HTMLSelectElement);
  setFieldValue(backendSelect, 'azure_ai_search');
  expect(textInput.required).toBe(true);
  expect(idInput.required).toBe(true);

  setFieldValue(textInput, 'content');
  setFieldValue(idInput, 'chunk_id');
  setFieldValue(findControl(target, 'Title field'), 'doc_title');
  setFieldValue(findControl(target, 'URL field'), 'source_url');
  setFieldValue(findControl(target, 'Search fields'), 'doc_title, content');

  clickButton(target, 'Add field');
  setFieldValue(findControl(target, 'Field 1 key'), 'department');
  setFieldValue(findControl(target, 'Field 1 value'), 'dept_code');

  const rawJson = findControl(target, 'Field mappings (JSON)', HTMLTextAreaElement);
  expect(JSON.parse(rawJson.value)).toEqual({
    text: 'content',
    id: 'chunk_id',
    title: 'doc_title',
    url: 'source_url',
    search: ['doc_title', 'content'],
    metadata: { department: 'dept_code' }
  });

  submitForm(target);
  await eventually(() => expect(submittedBody).toBeDefined());
  expect(submittedBody?.fields).toEqual({
    text: 'content',
    id: 'chunk_id',
    title: 'doc_title',
    url: 'source_url',
    search: ['doc_title', 'content'],
    metadata: { department: 'dept_code' }
  });

  // Unknown key in Edit as JSON is preserved when editing a structured field, and triggers validation error
  setFieldValue(rawJson, JSON.stringify({ text: 'content', id: 'chunk_id', extra: 'keep' }));
  setFieldValue(findControl(target, 'Title field'), 'updated_title');
  expect(JSON.parse(rawJson.value)).toEqual({ text: 'content', id: 'chunk_id', title: 'updated_title', extra: 'keep' });

  submitForm(target);
  await eventually(() => expect(reportedError(rawJson)).toBe('Unknown field mapping key "extra".'));
  expect(rawJson.closest('details')?.open).toBe(true);
});

it('switches Target ID to a route-scoped target picker when a route is selected and renders structured revision metadata above collapsed raw JSON', async () => {
  const existingBinding = {
    id: 'rb-1',
    revision_id: 'rev-1',
    revision: 2,
    project_id: 'proj-1',
    name: 'Docs search',
    route: 'docs-retrieval',
    target_id: 'target-1',
    backend: 'azure_ai_search',
    backend_resource: 'docs-index',
    enabled: true,
    fields: { text: 'content', id: 'chunk_id' },
    key_grants: ['key-1'],
    etag: 'etag-1',
    retired_at: null,
    provider_id: 'prov-1'
  };

  const { target } = mountBindings((request) => {
    const url = new URL(request.url);
    if (url.pathname === '/api/v1/retrieval-bindings') {
      return json({ items: [existingBinding], next_cursor: null });
    }
    if (url.pathname === '/api/v1/retrieval-bindings/rb-1') {
      return json(existingBinding);
    }
    if (url.pathname === '/api/v1/retrieval-bindings/rb-1/revisions/rev-1') {
      return json({
        id: 'rev-1',
        binding_id: 'rb-1',
        revision: 2,
        definition: {
          project_id: 'proj-1',
          name: 'Docs search',
          route: 'docs-retrieval',
          target_id: 'target-1',
          backend: 'azure_ai_search',
          backend_resource: 'docs-index',
          enabled: true,
          fields: { text: 'content', id: 'chunk_id' },
          key_grants: ['key-1']
        }
      });
    }
    if (url.pathname === '/api/v1/routes') {
      return json({
        items: [
          {
            id: 'route-1',
            slug: 'docs-retrieval',
            state: 'active',
            latest_revision: {
              targets: [
                { id: 'target-1', provider_name: 'Azure OpenAI', provider_model: 'gpt-4.1', available: true },
                { id: 'target-2', provider_name: 'OpenAI', provider_model: 'gpt-4o', available: true }
              ]
            }
          }
        ],
        next_cursor: null
      });
    }
    return json({ items: [], next_cursor: null });
  });

  await eventually(() => expect(target.textContent).toContain('Docs search'));
  clickButton(target, 'Inspect / edit');

  // Target ID becomes a SelectField populated with the selected route's targets
  await eventually(() => {
    const targetSelect = findControl(target, 'Target ID', HTMLSelectElement);
    expect([...targetSelect.options].map((opt) => opt.value)).toContain('target-2');
    expect([...targetSelect.options].map((opt) => opt.textContent)).toContain('Azure OpenAI · gpt-4.1');
  });

  // Revision lookup is inside an expandable section, collapsed by default
  const inspectSection = [...target.querySelectorAll('details')].find((el) =>
    el.querySelector('summary')?.textContent?.includes('Inspect revision')
  );
  expect(inspectSection).toBeDefined();
  expect(inspectSection?.open).toBe(false);

  clickButton(target, 'Inspect revision');
  await eventually(() => expect(target.textContent).toContain('#2'));
  expect(target.textContent).toContain('docs-index');

  const rawJsonSection = [...target.querySelectorAll('details')].find((el) =>
    el.querySelector('summary')?.textContent?.includes('Raw revision JSON')
  );
  expect(rawJsonSection).toBeDefined();
  expect(rawJsonSection?.open).toBe(false);
});
