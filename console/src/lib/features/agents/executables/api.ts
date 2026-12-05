import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { ApiProblem, ensureOk, unwrap } from '#lib/management/http.js';

export type MCPExecutableList = components['schemas']['MCPExecutableList'];
export type MCPExecutablePermission =
  components['schemas']['MCPExecutablePermission'];

export async function listMCPExecutables(
  signal?: AbortSignal
): Promise<MCPExecutableList> {
  return unwrap(await apiClient.GET('/api/v1/mcp-executables', { signal }));
}

export async function reviewMCPExecutable(
  name: string
): Promise<MCPExecutablePermission> {
  return unwrap(
    await apiClient.POST('/api/v1/mcp-executables/{executable}/review', {
      params: { path: { executable: name } }
    })
  );
}

export async function permitMCPExecutable(
  review: MCPExecutablePermission
): Promise<MCPExecutablePermission> {
  return unwrap(
    await apiClient.POST('/api/v1/mcp-executables/{executable}/permit', {
      params: { path: { executable: review.name } },
      body: { digest: review.digest, acknowledge_risk: true }
    })
  );
}

export async function revokeMCPExecutable(
  review: MCPExecutablePermission
): Promise<void> {
  ensureOk(
    await apiClient.DELETE(
      '/api/v1/mcp-executables/{executable}/permissions/{digest}',
      {
        params: { path: { executable: review.name, digest: review.digest } }
      }
    )
  );
}

export function needsReauthentication(error: unknown): boolean {
  return error instanceof ApiProblem && error.problem.status === 428;
}
