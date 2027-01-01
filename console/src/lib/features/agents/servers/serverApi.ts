import { apiClient } from '#lib/session/client.js';
import type { components } from '#lib/management/schema.js';
import { ensureOk, unwrap, createHeaders, mutationHeaders } from '#lib/management/http.js';
import { collectAll } from '#lib/management/pagination.js';

export type MCPServer = components['schemas']['MCPServerResponse'];
export type MCPCatalogPreview = components['schemas']['MCPCatalogPreviewResponse'];
export type MCPServerUpdate = components['schemas']['UpdateMCPServerRequest'];
export type MCPServerToolTestRequest = components['schemas']['TestMCPServerToolRequest'];
export type MCPServerToolTestResponse = components['schemas']['MCPServerToolTestResponse'];
export type MCPCertifiedTool = MCPServer['catalog']['tools'][number];
export type MCPOpenAPIOperation = components['schemas']['MCPOpenAPIOperation'];
export type PreviewOpenAPISpecRequest = components['schemas']['PreviewOpenAPISpecRequest'];
export type PreviewOpenAPISpecResponse = components['schemas']['PreviewOpenAPISpecResponse'];
export type MCPServerCatalogEntry = components['schemas']['MCPServerCatalogEntry'];
export type MCPServerCatalogResponse = components['schemas']['MCPServerCatalogResponse'];

export const listServers = (signal?: AbortSignal) =>
  collectAll((query) => apiClient.GET('/api/v1/mcp-servers', { params: { query }, signal }));
export const listServerCatalog = async (signal?: AbortSignal) =>
  unwrap(await apiClient.GET('/api/v1/mcp-servers/catalog', { signal }));
export const getServer = async (id: string, signal?: AbortSignal) =>
  unwrap(await apiClient.GET('/api/v1/mcp-servers/{server_id}', { params: { path: { server_id: id } }, signal }));
export async function saveServer(current: MCPServer, input: MCPServerUpdate, requestId: string) {
  return unwrap(
    await apiClient.PUT('/api/v1/mcp-servers/{server_id}', {
      params: { path: { server_id: current.id }, header: mutationHeaders(current.etag, requestId) },
      body: input
    })
  );
}

export const createServer = async (body: components['schemas']['CreateMCPServerRequest'], requestId: string) =>
  unwrap(await apiClient.POST('/api/v1/mcp-servers', { body, params: { header: createHeaders(requestId) } }));
export const previewServerCatalog = async (id: string) =>
  unwrap(
    await apiClient.POST('/api/v1/mcp-servers/{server_id}/catalog-preview', { params: { path: { server_id: id } } })
  );
export const previewOpenAPISpec = async (body: PreviewOpenAPISpecRequest, signal?: AbortSignal) =>
  unwrap(await apiClient.POST('/api/v1/mcp-servers/openapi-preview', { body, signal }));
export const testServerTool = async (id: string, body: MCPServerToolTestRequest) =>
  unwrap(
    await apiClient.POST('/api/v1/mcp-servers/{server_id}/tool-tests', { params: { path: { server_id: id } }, body })
  );
export async function approveServerCatalog(
  review: Pick<MCPCatalogPreview, 'server_id' | 'etag' | 'discovered_protocol_version' | 'discovered_digest'>,
  requestId: string
) {
  return unwrap(
    await apiClient.POST('/api/v1/mcp-servers/{server_id}/catalog-approval', {
      params: { path: { server_id: review.server_id }, header: mutationHeaders(review.etag, requestId) },
      body: { protocol_version: review.discovered_protocol_version, digest: review.discovered_digest }
    })
  );
}
export const retireServer = async (server: Pick<MCPServer, 'id' | 'etag'>, requestId: string) =>
  ensureOk(
    await apiClient.DELETE('/api/v1/mcp-servers/{server_id}', {
      params: { path: { server_id: server.id }, header: mutationHeaders(server.etag, requestId) }
    })
  );
