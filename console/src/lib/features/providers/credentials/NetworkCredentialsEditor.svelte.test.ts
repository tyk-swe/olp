import { flushSync } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { accessibleName, labelContentNameMismatches, visibleLabel } from '#test/a11y.js';
import { clickButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import { ConfigurationDraft } from '#lib/features/providers/configuration/configurationDraft.svelte.js';
import type { ProviderEditor } from '#lib/features/providers/providerEditor.svelte.js';
import NetworkCredentialsEditor from './NetworkCredentialsEditor.svelte';

function openDisclosure(target: ParentNode, label: string) {
  const summary = [...target.querySelectorAll('summary')].find((el) => el.textContent?.trim() === label);
  const details = summary?.closest('details');
  if (!details) throw new Error(`Missing disclosure ${label}`);
  details.open = true;
  details.dispatchEvent(new Event('toggle'));
  flushSync();
  return details;
}

function mountEditor(stageNetworkCredential = vi.fn<(secret: string) => Promise<boolean>>(async () => true)) {
  serve(
    (request) => {
      if (new URL(request.url).pathname === '/api/v1/providers/prov-1/network-credentials') {
        return json({ items: [] });
      }
      return json({});
    },
    ['read', 'configure']
  );

  const draft = new ConfigurationDraft({
    kind: 'openai',
    auth_mode: 'api_key',
    profile_id: 'openai',
    profile_revision: '1'
  });
  const editor = {
    view: { refreshPending: false },
    snapshot: { data: { provider: { id: 'prov-1' } } },
    stageNetworkCredential,
    revokeNetworkCredential: vi.fn(),
    retryRefresh: vi.fn()
  } as unknown as ProviderEditor;

  const mounted = mountWithState(
    NetworkCredentialsEditor,
    { editor, draft, disabled: false, onChange: vi.fn() },
    { attach: true }
  );
  openDisclosure(mounted.target, 'Add or revoke network credentials');
  return { ...mounted, stageNetworkCredential };
}

describe('NetworkCredentialsEditor', () => {
  it('masks proxy auth, serializes multiline PEM blocks to valid JSON, and clears inputs on success', async () => {
    const stageNetworkCredential = vi.fn<(secret: string) => Promise<boolean>>(async () => true);
    const { target } = mountEditor(stageNetworkCredential);

    const proxyInput = findControl(target, 'Proxy authentication');
    expect(proxyInput.type).toBe('password');

    clickButton(target, 'Show');
    expect(proxyInput.type).toBe('text');

    setFieldValue(proxyInput, 'ops:secret@proxy.internal:8443');

    const certPem = '-----BEGIN CERTIFICATE-----\nLINE1\nLINE2\n-----END CERTIFICATE-----';
    const keyPem = '-----BEGIN PRIVATE KEY-----\nKEYLINE1\n-----END PRIVATE KEY-----';
    setFieldValue(findControl(target, 'Client certificate (PEM)', HTMLTextAreaElement), certPem);
    setFieldValue(findControl(target, 'Client private key (PEM)', HTMLTextAreaElement), keyPem);

    clickButton(target, 'Store and select network credential');
    await vi.waitFor(() => expect(stageNetworkCredential).toHaveBeenCalledTimes(1));

    const submitted = stageNetworkCredential.mock.calls[0][0];
    expect(JSON.parse(submitted)).toEqual({
      proxy_auth: 'ops:secret@proxy.internal:8443',
      client_cert_pem: certPem,
      client_key_pem: keyPem
    });

    flushSync();
    expect(findControl(target, 'Proxy authentication').value).toBe('');
    expect(findControl(target, 'Proxy authentication').type).toBe('password');
    expect(findControl(target, 'Client certificate (PEM)', HTMLTextAreaElement).value).toBe('');
    expect(findControl(target, 'Client private key (PEM)', HTMLTextAreaElement).value).toBe('');
    expect(findControl(target, 'Network credential JSON (write only)', HTMLTextAreaElement).value).toBe('');
  });

  it('imports PEM file contents and preserves custom keys from Edit as JSON', async () => {
    const stageNetworkCredential = vi.fn(async () => true);
    const { target } = mountEditor(stageNetworkCredential);

    const jsonTextarea = findControl(target, 'Network credential JSON (write only)', HTMLTextAreaElement);
    setFieldValue(jsonTextarea, JSON.stringify({ custom_ca_bundle: 'ca-data' }));

    const fileInputs = [...target.querySelectorAll<HTMLInputElement>('input[type="file"]')];
    expect(fileInputs.map((input) => input.accept)).toEqual(['.pem,.crt', '.pem,.key']);

    const pemFile = new File(['-----BEGIN CERTIFICATE-----\nIMPORTED\n-----END CERTIFICATE-----'], 'client.pem', {
      type: 'application/x-pem-file'
    });
    Object.defineProperty(fileInputs[0], 'files', { value: [pemFile], configurable: true });
    fileInputs[0].dispatchEvent(new Event('change', { bubbles: true }));

    await vi.waitFor(() =>
      expect(findControl(target, 'Client certificate (PEM)', HTMLTextAreaElement).value).toContain('IMPORTED')
    );

    expect(JSON.parse(jsonTextarea.value)).toEqual({
      custom_ca_bundle: 'ca-data',
      client_cert_pem: '-----BEGIN CERTIFICATE-----\nIMPORTED\n-----END CERTIFICATE-----'
    });
  });

  it('gives both Import .pem buttons unique accessible names starting with their visible label', () => {
    const { target } = mountEditor();
    const importButtons = [...target.querySelectorAll('button')].filter((el) => visibleLabel(el) === 'Import .pem');

    expect(importButtons.map(accessibleName)).toEqual([
      'Import .pem for client certificate',
      'Import .pem for client private key'
    ]);
    expect(labelContentNameMismatches(target)).toEqual([]);
  });
});
