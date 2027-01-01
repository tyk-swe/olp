import { describe, expect, it } from 'vitest';
import { mcpClientSnippet, mcpGatewayUrl, mcpServerKey } from './mcpSnippets.js';

describe('MCP client snippets', () => {
  const endpoint = 'https://gateway.example.test';

  it('normalizes trailing slashes and URL-encodes toolset_id in mcpGatewayUrl', () => {
    expect(mcpGatewayUrl(`${endpoint}/`)).toBe(`${endpoint}/mcp`);
    expect(mcpGatewayUrl(`${endpoint}///`, 'ts_01J9')).toBe(`${endpoint}/mcp?toolset_id=ts_01J9`);
    expect(mcpGatewayUrl(endpoint, 'team a/b&c=1')).toBe(`${endpoint}/mcp?toolset_id=team%20a%2Fb%26c%3D1`);
    expect(mcpGatewayUrl(endpoint, '   ')).toBe(`${endpoint}/mcp`);
  });

  it('normalizes server names into JSON keys and falls back to olp', () => {
    expect(mcpServerKey('GitHub MCP')).toBe('github-mcp');
    expect(mcpServerKey('  Ops / Prod_Tools!  ')).toBe('ops-prod-tools');
    expect(mcpServerKey('')).toBe('olp');
    expect(mcpServerKey(undefined)).toBe('olp');
  });

  it('generates Cursor mcpServers JSON that reads the key from the environment', () => {
    const raw = mcpClientSnippet({
      client: 'cursor',
      endpoint: `${endpoint}/`,
      toolsetId: 'ts_01J9',
      serverName: 'GitHub MCP'
    });
    expect(JSON.parse(raw)).toEqual({
      mcpServers: {
        'github-mcp': {
          url: `${endpoint}/mcp?toolset_id=ts_01J9`,
          headers: { Authorization: 'Bearer ${env:OLP_API_KEY}' }
        }
      }
    });
  });

  it('bridges Claude Desktop over stdio and keeps the secret out of the arguments', () => {
    const raw = mcpClientSnippet({ client: 'claude-desktop', endpoint, secret: 'olp_live_secret' });
    const parsed = JSON.parse(raw) as {
      mcpServers: { olp: { command: string; args: string[]; env: Record<string, string> } };
    };
    const { command, args, env } = parsed.mcpServers.olp;
    expect(command).toBe('npx');
    expect(args).toContain(`${endpoint}/mcp`);
    expect(args).toContain('Authorization:${AUTH_HEADER}');
    expect(args.join(' ')).not.toContain('olp_live_secret');
    expect(env).toEqual({ AUTH_HEADER: 'Bearer olp_live_secret' });
  });

  it('generates valid VS Code servers JSON with http type and encoded secret', () => {
    const raw = mcpClientSnippet({
      client: 'vscode',
      endpoint,
      toolsetId: 'ts/alpha beta',
      secret: 'olp_secret_"quoted"',
      serverName: 'GitHub MCP'
    });
    const parsed = JSON.parse(raw) as {
      servers: Record<string, { type: string; url: string; headers: Record<string, string> }>;
    };
    expect(parsed).toEqual({
      servers: {
        'github-mcp': {
          type: 'http',
          url: `${endpoint}/mcp?toolset_id=ts%2Falpha%20beta`,
          headers: { Authorization: 'Bearer olp_secret_"quoted"' }
        }
      }
    });
  });

  it('generates cURL commands that expand $OLP_API_KEY for placeholders and shell-quote literal secrets', () => {
    const placeholderCurl = mcpClientSnippet({ client: 'curl', endpoint, toolsetId: 'ts_01J9' });
    expect(placeholderCurl).toContain(`curl -X POST '${endpoint}/mcp?toolset_id=ts_01J9'`);
    expect(placeholderCurl).toContain(`-H "Authorization: Bearer $OLP_API_KEY"`);
    expect(placeholderCurl).toContain(`-H 'Content-Type: application/json'`);
    expect(placeholderCurl).toContain(`-d '{"jsonrpc":"2.0","id":1,"method":"initialize",`);

    const literalCurl = mcpClientSnippet({ client: 'curl', endpoint, secret: "olp_live_'$HOME'`id`" });
    expect(literalCurl).toContain(`curl -X POST '${endpoint}/mcp'`);
    expect(literalCurl).toContain(`-H 'Authorization: Bearer olp_live_'\\''$HOME'\\''\`id\`'`);
  });
});
