import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { ifMatch, unwrap, unwrapAuthorizationUrl } from '#lib/management/http.js';

type Schemas = components['schemas'];

export type OidcConfiguration = Schemas['OidcConfigurationResponse'];
export type OidcConfigurationInput = Schemas['OidcConfigurationRequest'];

export async function getOidcConfiguration(signal?: AbortSignal): Promise<OidcConfiguration | null> {
  const response = await apiClient.GET('/api/v1/oidc/configuration', { signal });
  if (response.response.status === 404) return null;
  return unwrap(response);
}

export async function putOidcConfiguration(input: OidcConfigurationInput, etag?: string): Promise<OidcConfiguration> {
  return unwrap(
    await apiClient.PUT('/api/v1/oidc/configuration', {
      params: { header: etag === undefined ? {} : ifMatch(etag) },
      body: input
    })
  );
}

export async function beginOidcLink(): Promise<string> {
  const response = await apiClient.POST('/api/v1/oidc/link');
  return unwrapAuthorizationUrl(unwrap(response).authorization_url, 'The OIDC authorization response is invalid');
}

export const oidcKeys = { configuration: () => ['oidc', 'configuration'] as const };
