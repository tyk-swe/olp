import { flushSync } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import { findControl, mountWithState, setFieldValue } from '#test/mount.js';
import MCPConnectPanel from './MCPConnectPanel.svelte';

vi.mock('$app/paths', () => ({ resolve: (path: string) => (path.startsWith('/') ? path : `/${path}`) }));

describe('MCPConnectPanel', () => {
  it('switches across Claude Desktop, Cursor, VS Code, and cURL and displays the tools-scope note', () => {
    const { target } = mountWithState(
      MCPConnectPanel,
      { endpoint: 'https://gateway.example.test', serverName: 'GitHub MCP', toolsetId: 'ts_01J9' },
      { attach: true }
    );

    expect(target.textContent).toContain('tools');
    expect(target.textContent).toContain('Authorization: Bearer');
    expect(target.querySelector('.gateway-url-row code')?.textContent).toBe(
      'https://gateway.example.test/mcp?toolset_id=ts_01J9'
    );

    const radios = [...target.querySelectorAll<HTMLInputElement>('input[type="radio"]')];
    expect(radios.map((radio) => radio.value)).toEqual(['claude-desktop', 'cursor', 'vscode', 'curl']);

    const cursorParsed = JSON.parse(target.querySelector('pre')?.textContent ?? '') as {
      mcpServers: Record<string, { url: string; headers: { Authorization: string } }>;
    };
    expect(cursorParsed.mcpServers['github-mcp'].headers.Authorization).toBe('Bearer ${env:OLP_API_KEY}');

    const claudeRadio = radios.find((radio) => radio.value === 'claude-desktop')!;
    claudeRadio.click();
    flushSync();
    expect(target.querySelector('.snippet-label')?.textContent).toBe('Claude Desktop configuration');
    expect(JSON.parse(target.querySelector('pre')?.textContent ?? '')).toHaveProperty('mcpServers.github-mcp');

    const vscodeRadio = radios.find((radio) => radio.value === 'vscode')!;
    vscodeRadio.click();
    flushSync();
    expect(target.querySelector('.snippet-label')?.textContent).toBe('VS Code configuration');
    expect(JSON.parse(target.querySelector('pre')?.textContent ?? '')).toMatchObject({
      servers: { 'github-mcp': { type: 'http', url: 'https://gateway.example.test/mcp?toolset_id=ts_01J9' } }
    });

    const curlRadio = radios.find((radio) => radio.value === 'curl')!;
    curlRadio.click();
    flushSync();
    expect(target.querySelector('pre')?.textContent).toContain(
      "curl -X POST 'https://gateway.example.test/mcp?toolset_id=ts_01J9'"
    );
    expect(target.querySelector('pre')?.textContent).toContain('-H "Authorization: Bearer $OLP_API_KEY"');
  });

  it('switches between published toolsets and the federated /mcp endpoint', () => {
    const { target } = mountWithState(
      MCPConnectPanel,
      {
        endpoint: 'https://gateway.example.test',
        serverName: 'GitHub MCP',
        toolsets: [
          { id: 'ts_01J9', name: 'engineering-tools' },
          { id: 'ts_02K8', name: 'ops-tools' }
        ],
        showApiKeysLink: true
      },
      { attach: true }
    );

    const select = findControl(target, 'Endpoint scope', HTMLSelectElement);
    expect(select.value).toBe('ts_01J9');
    expect(target.querySelector('.gateway-url-row code')?.textContent).toBe(
      'https://gateway.example.test/mcp?toolset_id=ts_01J9'
    );

    setFieldValue(select, 'ts_02K8');
    expect(target.querySelector('.gateway-url-row code')?.textContent).toBe(
      'https://gateway.example.test/mcp?toolset_id=ts_02K8'
    );

    setFieldValue(select, '');
    expect(target.querySelector('.gateway-url-row code')?.textContent).toBe('https://gateway.example.test/mcp');

    const link = target.querySelector<HTMLAnchorElement>('a[href="/keys"]');
    expect(link?.textContent).toContain('Manage API keys');
  });

  it('embeds a one-time secret when provided', () => {
    const { target } = mountWithState(
      MCPConnectPanel,
      { endpoint: 'https://gateway.example.test', secret: 'olp_live_secret_123' },
      { attach: true }
    );

    const parsed = JSON.parse(target.querySelector('pre')?.textContent ?? '') as {
      mcpServers: { olp: { headers: { Authorization: string } } };
    };
    expect(parsed.mcpServers.olp.headers.Authorization).toBe('Bearer olp_live_secret_123');
  });
});
