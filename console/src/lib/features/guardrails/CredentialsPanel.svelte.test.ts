import { expect, it, vi } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { mountWithState, reportedError, setFieldValue, submitForm } from '#test/mount.js';
import CredentialsPanel from './CredentialsPanel.svelte';

it('reports an unusable secret at the JSON field before writing it', async () => {
  const writes = vi.fn();
  serve(
    (request) => {
      if (request.method === 'POST') writes();
      return json({ items: [], next_cursor: null });
    },
    ['read', 'configure']
  );
  const { target } = mountWithState(
    CredentialsPanel,
    { projects: [{ id: 'project', name: 'Project' }] },
    { attach: true }
  );
  const secret = await eventually(() => {
    const found = target.querySelector('textarea');
    expect(found).not.toBeNull();
    return found!;
  });
  setFieldValue(target.querySelector('select')!, 'project');
  setFieldValue(target.querySelector('input')!, 'moderation');

  setFieldValue(secret, '["not", "an", "object"]');
  submitForm(target);
  await eventually(() => expect(document.activeElement).toBe(secret));
  expect(reportedError(secret)).toBe('Enter a credential JSON object');

  setFieldValue(secret, '{');
  submitForm(target);
  await eventually(() => expect(reportedError(secret)).toBeTruthy());
  expect(target.querySelector('[role="alert"]:not(.field-error)')).toBeNull();
  expect(writes).not.toHaveBeenCalled();
});

it('hides raw credential UUID from the primary column and exposes Copy ID in the row actions menu', async () => {
  const credentialId = '00000000-0000-4000-8000-000000000099';
  const writeText = vi.fn(async () => {});
  Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText } });
  serve(
    () => json({ items: [{ id: credentialId, name: 'Lakera key', project_id: 'project' }], next_cursor: null }),
    ['read', 'configure']
  );

  const { target } = mountWithState(
    CredentialsPanel,
    { projects: [{ id: 'project', name: 'Project' }] },
    { attach: true }
  );

  await eventually(() => expect(target.textContent).toContain('Lakera key'));
  const nameCell = target.querySelector('tbody tr td:first-child');
  expect(nameCell?.textContent?.trim()).toBe('Lakera key');
  expect(nameCell?.querySelector('code')).toBeNull();

  const copyButton = [...target.querySelectorAll<HTMLButtonElement>('button')].find(
    (button) => button.textContent?.trim() === 'Copy ID'
  );
  expect(copyButton).toBeDefined();
  copyButton!.click();
  await eventually(() => expect(writeText).toHaveBeenCalledWith(credentialId));
});
