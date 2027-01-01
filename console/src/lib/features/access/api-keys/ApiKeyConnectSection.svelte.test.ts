import { describe, expect, it, vi } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { mountWithState } from '#test/mount.js';
import ApiKeyConnectSection from './ApiKeyConnectSection.svelte';
import ApiKeySecretDialog from './ApiKeySecretDialog.svelte';

vi.mock('$app/paths', () => ({ resolve: (path: string) => (path.startsWith('/') ? path : `/${path}`) }));

const activeRoute = {
  id: 'route-1',
  slug: 'chat-prod',
  project_id: 'proj-1',
  state: 'active',
  latest_revision: { id: 'rev-1', operations: ['generation'] }
};

const routeCatalog = {
  items: [
    {
      id: 'chat-prod',
      samples: [
        { sdk: 'openai', operation: 'generation', code: 'response = client.chat.completions.create(model="chat-prod")' }
      ]
    }
  ]
};

describe('ApiKeyConnectSection', () => {
  it('shows MCPConnectPanel with an OLP_API_KEY reference for a tools-only key', () => {
    const { target } = mountWithState(
      ApiKeyConnectSection,
      { policy: { project_id: 'proj-1', scopes: ['tools'], allowed_toolsets: ['ts-1'], paused_at: null } },
      { attach: true }
    );

    expect(target.textContent).toContain('Connect MCP clients');
    expect(target.textContent).not.toContain('This key needs the inference scope');
    expect(target.querySelector('.gateway-url-row code')?.textContent).toMatch(/\/mcp$/);
    expect(target.querySelector('pre')?.textContent).toContain('Bearer ${env:OLP_API_KEY}');
  });

  it('explains how to grant toolset access instead of offering configs that cannot initialize', () => {
    const { target } = mountWithState(
      ApiKeyConnectSection,
      { policy: { project_id: 'proj-1', scopes: ['tools'], allowed_toolsets: [], paused_at: null } },
      { attach: true }
    );

    expect(target.textContent).toContain('Allowed published toolsets');
    expect(target.querySelector('.gateway-url-row')).toBeNull();
  });

  it('shows both inference ConnectQuickstart and MCPConnectPanel when a key has both scopes', async () => {
    serve(routes({ 'GET /api/v1/routes': { items: [activeRoute] }, 'GET /api/v1/catalog': routeCatalog }), ['read']);

    const { target } = mountWithState(
      ApiKeyConnectSection,
      { policy: { project_id: 'proj-1', scopes: ['inference', 'tools'], allowed_toolsets: ['ts-1'], paused_at: null } },
      { attach: true }
    );

    await eventually(() => {
      expect(target.querySelector('.base-url-row code')?.textContent).toMatch(/\/v1$/);
    });
    expect(target.textContent).toContain('chat-prod');
    expect(target.textContent).toContain('Connect MCP clients');
    expect(target.querySelector('.gateway-url-row code')?.textContent).toMatch(/\/mcp$/);
  });

  it('hides both quickstarts when the key is paused', () => {
    const { target } = mountWithState(
      ApiKeyConnectSection,
      { policy: { project_id: 'proj-1', scopes: ['inference', 'tools'], paused_at: '2026-12-30T00:00:00Z' } },
      { attach: true }
    );

    expect(target.textContent).toContain('Resume this key before sending gateway requests.');
    expect(target.querySelector('.gateway-url-row')).toBeNull();
    expect(target.querySelector('.base-url-row')).toBeNull();
  });
});

describe('ApiKeySecretDialog', () => {
  it('embeds the one-time secret into MCP client snippets for a tools-scoped key', () => {
    serve(routes({}), ['read']);
    const { target } = mountWithState(
      ApiKeySecretDialog,
      {
        secret: {
          id: 'key-1',
          lookup_id: 'olp_one_',
          secret: 'olp_one_time_secret_xyz',
          runtime_generation: { id: 'gen-1', sequence: 1 }
        },
        context: 'created',
        policy: { project_id: 'proj-1', scopes: ['tools'], allowed_toolsets: ['ts-1'], paused_at: null },
        onClose: vi.fn()
      },
      { attach: true }
    );

    expect(target.textContent).toContain('Connect MCP clients');
    expect(target.textContent).not.toContain('This key needs the inference scope');
    const pre = target.querySelector('pre')?.textContent ?? '';
    const parsed = JSON.parse(pre) as { mcpServers: { olp: { headers: { Authorization: string } } } };
    expect(parsed.mcpServers.olp.headers.Authorization).toBe('Bearer olp_one_time_secret_xyz');
  });
});
