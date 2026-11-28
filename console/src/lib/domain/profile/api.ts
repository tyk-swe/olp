import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap } from '#lib/management/http.js';

export type UserProfile = components['schemas']['UserDetailResponse'];
export type OidcIdentityList =
  components['schemas']['OidcIdentityListResponse'];

export async function getProfile(signal?: AbortSignal): Promise<UserProfile> {
  return unwrap(await apiClient.GET('/api/v1/profile', { signal }));
}

export async function listOidcIdentities(
  signal?: AbortSignal
): Promise<OidcIdentityList> {
  return unwrap(await apiClient.GET('/api/v1/oidc/identities', { signal }));
}
