import { describe, expect, it } from 'vitest';
import { buildImportCreateRequest, parseMcpJson } from './mcpJsonImport.js';

describe('parseMcpJson', () => {
  it('parses remote streamable_http servers and flags local stdio entries', () => {
    const raw = JSON.stringify({
      mcpServers: {
        github: {
          url: 'https://api.githubcopilot.com/mcp/',
          headers: { Authorization: 'Bearer ghp_super_secret_token', 'X-Custom-Tenant': 'acme-secret' }
        },
        'local-postgres': { command: 'npx', args: ['-y', '@modelcontextprotocol/server-postgres'] },
        broken: { url: 'ftp://invalid.example/mcp' }
      }
    });

    const result = parseMcpJson(raw);
    expect(result.ok).toBe(true);
    if (!result.ok) return;

    expect(result.remote).toHaveLength(1);
    expect(result.remote[0]).toMatchObject({
      name: 'github',
      endpoint: 'https://api.githubcopilot.com/mcp/',
      selected: true,
      credential: '',
      hadAuthorizationHeader: true,
      strippedHeaderNames: ['X-Custom-Tenant'],
      status: 'pending'
    });
    // Secret header values must never be retained in parsed output
    expect(JSON.stringify(result)).not.toContain('ghp_super_secret_token');
    expect(JSON.stringify(result)).not.toContain('acme-secret');

    expect(result.stdio).toHaveLength(1);
    expect(result.stdio[0]).toMatchObject({ name: 'local-postgres', command: 'npx' });
    expect(result.stdio[0].reason).toContain('SHA256');

    expect(result.invalid).toHaveLength(1);
    expect(result.invalid[0].name).toBe('broken');
  });

  it('supports VS Code "servers" root key and builds CreateMCPServerRequest', () => {
    const raw = JSON.stringify({ servers: { linear: { type: 'http', url: 'https://mcp.linear.app/mcp' } } });

    const result = parseMcpJson(raw);
    expect(result.ok).toBe(true);
    if (!result.ok) return;
    expect(result.remote).toHaveLength(1);

    const req = buildImportCreateRequest({ ...result.remote[0], credential: 'tok_123' }, 'proj-1');
    expect(req).toMatchObject({
      name: 'linear',
      project_id: 'proj-1',
      transport: 'streamable_http',
      endpoint: 'https://mcp.linear.app/mcp',
      enabled: true,
      credential: 'tok_123'
    });

    const reqNoCred = buildImportCreateRequest(result.remote[0], 'proj-1');
    expect(reqNoCred).not.toHaveProperty('credential');
  });

  it('rejects malformed or empty JSON documents', () => {
    expect(parseMcpJson('')).toEqual({ ok: false, error: 'Paste mcp.json contents or upload a JSON file.' });
    expect(parseMcpJson('{bad')).toEqual({
      ok: false,
      error: 'Enter valid JSON. Could not parse the mcp.json document.'
    });
    expect(parseMcpJson('{}').ok).toBe(false);
    expect(parseMcpJson('{"mcpServers": {}}').ok).toBe(false);
  });
});
