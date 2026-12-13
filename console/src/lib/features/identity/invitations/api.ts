import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap, unwrapPage, createHeaders } from '#lib/management/http.js';
import { DEFAULT_PAGE_SIZE } from '#lib/management/pageSizes.js';
import type { CursorPage } from '#lib/management/http.js';

type Schemas = components['schemas'];

export type Invitation = Schemas['InvitationResponse'];
export type InvitationSecret = Schemas['CreateInvitationResponse'];

export async function listInvitationPage(cursor?: string, signal?: AbortSignal): Promise<CursorPage<Invitation>> {
  return unwrapPage(
    await apiClient.GET('/api/v1/invitations', { params: { query: { limit: DEFAULT_PAGE_SIZE, cursor } }, signal })
  );
}

export async function createInvitation(
  email: string,
  role: string,
  expiresInHours: number | undefined,
  requestId: string
): Promise<InvitationSecret> {
  return unwrap(
    await apiClient.POST('/api/v1/invitations', {
      params: { header: createHeaders(requestId) },
      // Omitting the field lets the API apply its seven-day default; it caps
      // the lifetime at thirty days (720 hours).
      body: { email, role, ...(expiresInHours ? { expires_in_hours: expiresInHours } : {}) }
    })
  );
}

export async function revokeInvitation(id: string, requestId: string): Promise<void> {
  unwrap(
    await apiClient.DELETE('/api/v1/invitations/{invitation_id}', {
      params: { path: { invitation_id: id }, header: createHeaders(requestId) }
    })
  );
}

export const invitationKeys = { page: (cursor?: string) => ['invitations', 'page', cursor ?? 'first'] as const };
