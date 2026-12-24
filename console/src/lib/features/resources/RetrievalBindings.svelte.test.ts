import { flushSync } from 'svelte';
import { expect, it } from 'vitest';
import type { ManagementOperation } from '#lib/management/requirements.js';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, mountWithState, reportedError, submitForm } from '#test/mount.js';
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
