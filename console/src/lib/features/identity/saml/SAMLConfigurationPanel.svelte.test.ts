import { expect, it, vi } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState, reportedError, setFieldValue, submitForm } from '#test/mount.js';
import SAMLConfigurationPanel from './SAMLConfigurationPanel.svelte';

function refusal(field: string, message: string) {
  return json({ title: 'Validation failed', status: 422, errors: { [field]: [{ code: 'invalid', message }] } }, 422);
}

it('reports each refused value at the input that holds it', async () => {
  const saves = vi.fn();
  serve(
    (request) => {
      if (request.method === 'GET') return json({ title: 'Not found', status: 404 }, 404);
      if (request.method === 'POST') return refusal('url', 'Use a safe identity metadata URL.');
      saves();
      return refusal('metadata_xml', 'Import one SAML 2.0 IdP descriptor.');
    },
    ['access', 'access_read']
  );
  const { target } = mountWithState(SAMLConfigurationPanel, {}, { attach: true });
  await eventually(() => expect(findButton(target, 'Save SAML configuration')).toBeDefined());
  const url = findControl(target, 'Metadata URL');
  const metadata = findControl(target, 'Identity provider metadata XML', HTMLTextAreaElement);
  const mappings = findControl(target, 'Email role mappings (JSON)', HTMLTextAreaElement);

  setFieldValue(url, 'https://id.example.test/metadata');
  findButton(target, 'Import metadata')!.click();
  await eventually(() => expect(document.activeElement).toBe(url));
  expect(reportedError(url)).toBe('Use a safe identity metadata URL.');

  setFieldValue(mappings, '[');
  submitForm(target);
  await eventually(() => expect(document.activeElement).toBe(mappings));
  expect(reportedError(mappings)).toBeTruthy();
  expect(reportedError(url)).toBeUndefined();
  expect(saves).not.toHaveBeenCalled();

  setFieldValue(mappings, '   ');
  submitForm(target);
  await eventually(() => expect(document.activeElement).toBe(metadata));
  expect(reportedError(metadata)).toBe('Import one SAML 2.0 IdP descriptor.');
  expect(reportedError(mappings)).toBeUndefined();
  expect(target.querySelector('[role="alert"]:not(.field-error)')).toBeNull();
});

it('syncs structured claim-value=role lines with Edit as JSON and preserves unknown keys', async () => {
  const saves = vi.fn();
  serve(
    async (request) => {
      if (request.method === 'GET') {
        return json({
          enabled: true,
          metadata_xml: '<EntityDescriptor />',
          default_role: 'viewer',
          email_role_mappings: [{ claim_value: 'alice@example.com', role: 'operator', source: 'idp' }],
          group_role_mappings: [],
          service_provider_id: 'https://console.example.test',
          signing_certificate: '-----BEGIN CERTIFICATE-----\ntest\n-----END CERTIFICATE-----'
        });
      }
      const body = await request.json();
      saves(body);
      return json({
        ...body,
        service_provider_id: 'https://console.example.test',
        signing_certificate: '-----BEGIN CERTIFICATE-----\ntest\n-----END CERTIFICATE-----'
      });
    },
    ['access', 'access_read']
  );
  const { target } = mountWithState(SAMLConfigurationPanel, {}, { attach: true });
  await eventually(() => expect(findButton(target, 'Save SAML configuration')).toBeDefined());

  const emailLines = findControl(target, 'Email mappings', HTMLTextAreaElement);
  const emailJson = findControl(target, 'Email role mappings (JSON)', HTMLTextAreaElement);
  expect(emailLines.value).toBe('alice@example.com=operator');

  setFieldValue(emailLines, 'alice@example.com=owner\nbob@example.com=viewer');
  expect(JSON.parse(emailJson.value)).toEqual([
    { claim_value: 'alice@example.com', role: 'owner', source: 'idp' },
    { claim_value: 'bob@example.com', role: 'viewer' }
  ]);

  submitForm(target);
  await eventually(() =>
    expect(saves).toHaveBeenCalledExactlyOnceWith(
      expect.objectContaining({
        email_role_mappings: [
          { claim_value: 'alice@example.com', role: 'owner', source: 'idp' },
          { claim_value: 'bob@example.com', role: 'viewer' }
        ]
      })
    )
  );
});
