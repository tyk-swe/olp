import { expect, it, vi } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findControl, mountWithState, reportedError, setFieldValue, submitForm } from '#test/mount.js';
import OidcConfigurationPanel from './OidcConfigurationPanel.svelte';

it('reports each refused setting at the input that holds it', async () => {
  const saves = vi.fn();
  serve(
    async (request) => {
      if (request.method === 'GET') return json({ title: 'Not found', status: 404 }, 404);
      saves(await request.json());
      return json(
        {
          title: 'Validation failed',
          status: 422,
          errors: { discovery_url: [{ code: 'invalid', message: 'Invalid OIDC discovery document.' }] }
        },
        422
      );
    },
    ['read', 'access', 'access_read']
  );
  const { target } = mountWithState(OidcConfigurationPanel, {}, { attach: true });
  const issuer = await eventually(() => {
    const input = findControl(target, 'Expected issuer');
    expect(input.disabled).toBe(false);
    return input;
  });
  const discovery = findControl(target, 'Discovery URL');
  const clientId = findControl(target, 'Client ID');
  const mappings = target.querySelector('textarea')!;
  submitForm(target);
  await eventually(() =>
    expect(saves).toHaveBeenCalledWith(
      expect.objectContaining({ enabled: false, issuer: '', discovery_url: '', client_id: '' })
    )
  );
  await eventually(() => expect(reportedError(discovery)).toBe('Invalid OIDC discovery document.'));
  saves.mockClear();
  findControl(target, 'Enabled').click();
  setFieldValue(issuer, 'https://id.example.test');
  setFieldValue(discovery, 'id.example.test');
  setFieldValue(mappings, 'owner@example.test');

  submitForm(target);
  await eventually(() => expect(document.activeElement).toBe(discovery));
  expect(reportedError(discovery)).toBe('Enter the discovery URL.');
  expect(reportedError(clientId)).toBe('Enter the client ID.');
  expect(reportedError(mappings)).toBeTruthy();
  expect(reportedError(issuer)).toBeUndefined();
  expect(saves).not.toHaveBeenCalled();

  setFieldValue(discovery, 'https://id.example.test/discovery');
  setFieldValue(clientId, 'console');
  setFieldValue(findControl(target, 'Scopes'), 'openid read,write');
  setFieldValue(mappings, '');
  submitForm(target);
  await eventually(() => expect(reportedError(discovery)).toBe('Invalid OIDC discovery document.'));
  expect(saves).toHaveBeenCalledWith(expect.objectContaining({ scopes: ['openid', 'read,write'] }));
  expect(reportedError(mappings)).toBeUndefined();
  expect(target.querySelector('[role="alert"]:not(.field-error)')).toBeNull();
});

it('supports structured OIDC role mapping rows synced with Edit as JSON', async () => {
  const saves = vi.fn();
  serve(
    async (request) => {
      if (request.method === 'GET') {
        return json({
          discovery_url: 'https://id.example.test/.well-known/openid-configuration',
          issuer: 'https://id.example.test',
          client_id: 'console',
          has_client_secret: true,
          enabled: true,
          scopes: ['openid', 'profile', 'email'],
          email_claim: 'email',
          groups_claim: 'groups',
          default_role: 'viewer',
          email_role_mappings: [{ claim_value: 'owner@example.com', role: 'owner', source: 'oidc' }],
          group_role_mappings: [{ claim_value: 'platform-team', role: 'operator' }],
          etag: 'oidc-etag-1'
        });
      }
      const body = await request.json();
      saves(body);
      return json({ ...body, has_client_secret: true, etag: 'oidc-etag-2' });
    },
    ['read', 'access', 'access_read']
  );

  const { target } = mountWithState(OidcConfigurationPanel, {}, { attach: true });
  const emailClaim = await eventually(() => findControl(target, 'Email claim value 1', HTMLInputElement));
  expect(emailClaim.value).toBe('owner@example.com');

  const groupRole = target.querySelector<HTMLSelectElement>('select[aria-label="Role for platform-team"]')!;
  setFieldValue(groupRole, 'developer');

  const addButtons = [...target.querySelectorAll<HTMLButtonElement>('button')].filter((button) =>
    button.textContent?.includes('Add mapping')
  );
  addButtons[0].click();
  const secondEmail = await eventually(() => findControl(target, 'Email claim value 2', HTMLInputElement));
  setFieldValue(secondEmail, 'alice@acme.example.com');
  const secondRole = target.querySelector<HTMLSelectElement>('select[aria-label="Role for alice@acme.example.com"]')!;
  setFieldValue(secondRole, 'operator');

  const emailJson = findControl(target, 'Email role mappings (JSON)', HTMLTextAreaElement);
  expect(JSON.parse(emailJson.value)).toEqual([
    { claim_value: 'owner@example.com', role: 'owner', source: 'oidc' },
    { claim_value: 'alice@acme.example.com', role: 'operator' }
  ]);

  submitForm(target);
  await eventually(() =>
    expect(saves).toHaveBeenCalledExactlyOnceWith(
      expect.objectContaining({
        email_role_mappings: [
          { claim_value: 'owner@example.com', role: 'owner', source: 'oidc' },
          { claim_value: 'alice@acme.example.com', role: 'operator' }
        ],
        group_role_mappings: [{ claim_value: 'platform-team', role: 'developer' }]
      })
    )
  );
});
