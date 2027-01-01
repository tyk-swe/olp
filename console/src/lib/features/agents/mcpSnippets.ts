import { DEFAULT_API_KEY_PLACEHOLDER } from '#lib/features/access/api-keys/sdkSnippets.js';

export const MCP_API_KEY_PLACEHOLDER = DEFAULT_API_KEY_PLACEHOLDER;

// Cursor and VS Code expand this form in mcp.json headers, not a bare $NAME (2027-01-01: cursor.com/docs/mcp,
// code.visualstudio.com/docs/agents/reference/mcp-configuration).
const EDITOR_API_KEY_REFERENCE = '${env:OLP_API_KEY}';

// claude_desktop_config.json launches stdio servers only, so Claude Desktop needs this bridge
// (2027-01-01: github.com/geelen/mcp-remote).
const MCP_REMOTE_PACKAGE = 'mcp-remote@0.19.1';

export type MCPClientTarget = 'claude-desktop' | 'cursor' | 'vscode' | 'curl';

export type MCPClientOption = { readonly value: MCPClientTarget; readonly label: string };

export const MCP_CLIENT_TARGETS: readonly MCPClientOption[] = [
  { value: 'claude-desktop', label: 'Claude Desktop' },
  { value: 'cursor', label: 'Cursor' },
  { value: 'vscode', label: 'VS Code' },
  { value: 'curl', label: 'cURL' }
];

export type MCPSnippetOptions = {
  client: MCPClientTarget;
  endpoint: string;
  toolsetId?: string;
  secret?: string;
  serverName?: string;
};

export function mcpServerKey(name?: string): string {
  const normalized = (name ?? '')
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+|-+$/g, '');
  return normalized || 'olp';
}

export function mcpGatewayUrl(endpoint: string, toolsetId?: string): string {
  const origin = endpoint.trim().replace(/\/+$/, '');
  const base = `${origin}/mcp`;
  const trimmedToolsetId = toolsetId?.trim();
  if (!trimmedToolsetId) return base;
  return `${base}?toolset_id=${encodeURIComponent(trimmedToolsetId)}`;
}

function shellQuote(value: string): string {
  return `'${value.replace(/'/g, `'\\''`)}'`;
}

function curlAuthHeader(secret: string): string {
  if (secret === MCP_API_KEY_PLACEHOLDER) {
    return `"Authorization: Bearer ${MCP_API_KEY_PLACEHOLDER}"`;
  }
  return shellQuote(`Authorization: Bearer ${secret}`);
}

export function mcpClientSnippet({ client, endpoint, toolsetId, secret, serverName }: MCPSnippetOptions): string {
  const url = mcpGatewayUrl(endpoint, toolsetId);
  const key = mcpServerKey(serverName);

  if (client === 'claude-desktop') {
    // The header travels through env: the key stays out of argv, and no argument contains a space.
    const server = {
      command: 'npx',
      args: ['-y', MCP_REMOTE_PACKAGE, url, '--header', 'Authorization:${AUTH_HEADER}'],
      // Claude Desktop expands no variables here, so the reader has to paste the key.
      env: { AUTH_HEADER: `Bearer ${secret || '<your OLP API key>'}` }
    };
    return JSON.stringify({ mcpServers: { [key]: server } }, null, 2);
  }

  if (client !== 'curl') {
    const headers = { Authorization: `Bearer ${secret || EDITOR_API_KEY_REFERENCE}` };
    return client === 'cursor'
      ? JSON.stringify({ mcpServers: { [key]: { url, headers } } }, null, 2)
      : JSON.stringify({ servers: { [key]: { type: 'http', url, headers } } }, null, 2);
  }

  // The gateway refuses every other method until a session exists, so a one-shot check must initialize.
  const payload = JSON.stringify({
    jsonrpc: '2.0',
    id: 1,
    method: 'initialize',
    params: { protocolVersion: '2025-11-25', capabilities: {}, clientInfo: { name: 'curl', version: '1.0' } }
  });
  return [
    `curl -X POST ${shellQuote(url)} \\`,
    `  -H ${curlAuthHeader(secret || MCP_API_KEY_PLACEHOLDER)} \\`,
    `  -H 'Content-Type: application/json' \\`,
    `  -d ${shellQuote(payload)}`
  ].join('\n');
}
