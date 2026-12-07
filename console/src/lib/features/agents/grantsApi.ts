import { apiClient } from '#lib/session/client.js';
import type { components } from '#lib/management/schema.js';
import {
  unwrap,
  unwrapAuthorizationUrl,
  unwrapPage,
  type Fetched
} from '#lib/management/http.js';
import { COLLECTION_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { collectCursorPages } from '#lib/management/pagination.js';

export const listMCPGrants = (signal?: AbortSignal) =>
  collectCursorPages(async (cursor) =>
    unwrapPage(
      await apiClient.GET('/api/v1/mcp-user-grants', {
        params: { query: { cursor, limit: COLLECTION_PAGE_SIZE } },
        signal
      })
    )
  );
export const startMCPGrant = async (serverID: string, keyID: string) =>
  unwrap(
    await apiClient.POST('/api/v1/mcp-servers/{server_id}/grant-enrollments', {
      params: { path: { server_id: serverID } },
      body: { api_key_id: keyID }
    })
  );
export const startAgentGrant = async (agentID: string, keyID: string) =>
  unwrap(
    await apiClient.POST('/api/v1/agents/{agent_id}/grant-enrollments', {
      params: { path: { agent_id: agentID } },
      body: { api_key_id: keyID }
    })
  );
export const claimMCPGrant = async (
  enrollmentID: string,
  handoffToken: string
) =>
  unwrap(
    await apiClient.POST('/api/v1/mcp-grant-enrollments/claim', {
      body: { enrollment_id: enrollmentID, handoff_token: handoffToken }
    })
  );
export const revokeMCPGrant = async (grantID: string) =>
  unwrap(
    await apiClient.DELETE('/api/v1/mcp-user-grants/{grant_id}', {
      params: { path: { grant_id: grantID } }
    })
  );

export type MCPGrantAuthorization =
  components['schemas']['MCPGrantAuthorization'];
export type MCPGrantFlow =
  components['schemas']['MCPGrantAuthorizationRequest']['flow'];

function grantAuthorization(fetched: Fetched<MCPGrantAuthorization>) {
  const authorization = unwrap(fetched);
  const { authorization_url, device } = authorization;
  const title = 'The personal grant authorization response is invalid';
  return {
    ...authorization,
    ...(authorization_url !== undefined && {
      authorization_url: unwrapAuthorizationUrl(authorization_url, title)
    }),
    ...(device !== undefined && {
      device: {
        ...device,
        verification_url: unwrapAuthorizationUrl(
          device?.verification_url,
          title
        )
      }
    })
  };
}

export async function authorizeMCPGrant(
  enrollmentID: string,
  flow: MCPGrantFlow
) {
  return grantAuthorization(
    await apiClient.POST(
      '/api/v1/mcp-grant-enrollments/{enrollment_id}/authorize',
      {
        params: { path: { enrollment_id: enrollmentID } },
        body: { flow }
      }
    )
  );
}
export async function completeMCPGrant(
  enrollmentID: string,
  code: string,
  state: string
) {
  return grantAuthorization(
    await apiClient.POST(
      '/api/v1/mcp-grant-enrollments/{enrollment_id}/complete',
      {
        params: { path: { enrollment_id: enrollmentID } },
        body: { code, state }
      }
    )
  );
}
export async function pollMCPGrant(enrollmentID: string) {
  return grantAuthorization(
    await apiClient.POST('/api/v1/mcp-grant-enrollments/{enrollment_id}/poll', {
      params: { path: { enrollment_id: enrollmentID } }
    })
  );
}
