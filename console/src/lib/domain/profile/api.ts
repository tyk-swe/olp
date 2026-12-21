import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap } from '#lib/management/http.js';
import { queryOptions } from '@tanstack/svelte-query';

export type UserProfile = components['schemas']['UserDetailResponse'];
export type OidcIdentityList = components['schemas']['OidcIdentityListResponse'];

export async function getProfile(signal?: AbortSignal): Promise<UserProfile> {
  return unwrap(await apiClient.GET('/api/v1/profile', { signal }));
}

export async function listOidcIdentities(signal?: AbortSignal): Promise<OidcIdentityList> {
  return unwrap(await apiClient.GET('/api/v1/oidc/identities', { signal }));
}

const root = ['profile'] as const;
const sessionsRoot = [...root, 'sessions'] as const;

export const profileKeys = {
  current: () => root,
  sessionsRoot,
  sessions: (cursor?: string) => [...sessionsRoot, cursor ?? 'first'] as const,
  oidcIdentities: () => [...root, 'oidc-identities'] as const,
  saml: () => [...root, 'saml'] as const,
  mfa: () => [...root, 'mfa'] as const
};

export const profileQueries = {
  current: () => queryOptions({ queryKey: profileKeys.current(), queryFn: ({ signal }) => getProfile(signal) }),
  oidcIdentities: () =>
    queryOptions({ queryKey: profileKeys.oidcIdentities(), queryFn: ({ signal }) => listOidcIdentities(signal) })
};
