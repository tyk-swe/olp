import { apiClient } from '#lib/session/client.js';
import type { components } from '#lib/management/schema.js';
import { unwrap } from '#lib/management/http.js';

export type DelegationConsentRequest =
  components['schemas']['DelegationConsentRequest'];
export type DelegationConsent = components['schemas']['DelegationConsent'];

export async function getDelegationOptions(
  keyID: string,
  signal?: AbortSignal
) {
  return unwrap(
    await apiClient.GET('/api/v1/delegation-options', {
      params: { query: { api_key_id: keyID } },
      signal
    })
  );
}

export async function createDelegationConsent(
  input: DelegationConsentRequest
): Promise<DelegationConsent> {
  return unwrap(
    await apiClient.POST('/api/v1/delegation-consents', { body: input })
  );
}
