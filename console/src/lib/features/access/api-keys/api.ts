import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap, createHeaders, ifMatch, mutationHeaders } from '#lib/management/http.js';
import type { ApiKey } from '#lib/domain/api-keys/api.js';

type Schemas = components['schemas'];

export type CreateApiKeyInput = Schemas['CreateApiKeyRequest'];
export type UpdateApiKeyInput = Schemas['UpdateApiKeyRequest'];
export type CreatePersonalApiKeyInput = Schemas['CreatePersonalApiKeyRequest'];
export type ApiKeyMutation = Schemas['ApiKeyMutationResponse'];
export type ClaimRotatedApiKeySecretResponse = Schemas['ClaimRotatedApiKeySecretResponse'];
export type ApiKeySecret =
  Schemas['CreateApiKeyResponse'] | Schemas['RotateApiKeyResponse'] | ClaimRotatedApiKeySecretResponse;
export type ApiKeyPause = Schemas['ApiKeyPauseResponse'];
export type ApiKeyPauseRollout = Schemas['ApiKeyPauseRolloutResponse'];
export type BulkApiKeysAction = Schemas['BulkApiKeysAction'];
export type BulkApiKeyTarget = Schemas['BulkApiKeyTarget'];
export type BulkApiKeysResponse = Schemas['BulkApiKeysResponse'];
export type ResetApiKeySpendResponse = Schemas['ResetApiKeySpendResponse'];

export async function createPersonalApiKey(input: CreatePersonalApiKeyInput, requestId: string): Promise<ApiKeySecret> {
  return unwrap(
    await apiClient.POST('/api/v1/personal-api-keys', { params: { header: createHeaders(requestId) }, body: input })
  );
}

export async function rotatePersonalApiKey(
  key: Pick<ApiKey, 'id' | 'etag'>,
  overlapSeconds: number,
  idempotencyKey: string
): Promise<ApiKeySecret> {
  return unwrap(
    await apiClient.POST('/api/v1/personal-api-keys/{api_key_id}/rotate', {
      params: { path: { api_key_id: key.id }, header: mutationHeaders(key.etag, idempotencyKey) },
      body: { overlap_seconds: overlapSeconds }
    })
  );
}

export async function claimRotatedPersonalApiKeySecret(
  key: Pick<ApiKey, 'id'>
): Promise<ClaimRotatedApiKeySecretResponse> {
  return unwrap(
    await apiClient.POST('/api/v1/personal-api-keys/{api_key_id}/claim-rotated-secret', {
      params: { path: { api_key_id: key.id } }
    })
  );
}

export async function pausePersonalApiKey(key: Pick<ApiKey, 'id' | 'etag'>, requestId: string): Promise<ApiKeyPause> {
  return unwrap(
    await apiClient.POST('/api/v1/personal-api-keys/{api_key_id}/pause', {
      params: { path: { api_key_id: key.id }, header: mutationHeaders(key.etag, requestId) }
    })
  );
}

export async function resumePersonalApiKey(key: Pick<ApiKey, 'id' | 'etag'>, requestId: string): Promise<ApiKeyPause> {
  return unwrap(
    await apiClient.POST('/api/v1/personal-api-keys/{api_key_id}/resume', {
      params: { path: { api_key_id: key.id }, header: mutationHeaders(key.etag, requestId) }
    })
  );
}

export async function revokePersonalApiKey(key: Pick<ApiKey, 'id' | 'etag'>, requestId: string): Promise<void> {
  const response = await apiClient.POST('/api/v1/personal-api-keys/{api_key_id}/revoke', {
    params: { path: { api_key_id: key.id }, header: mutationHeaders(key.etag, requestId) }
  });
  unwrap(response);
}

export async function createApiKey(input: CreateApiKeyInput, requestId: string): Promise<ApiKeySecret> {
  return unwrap(
    await apiClient.POST('/api/v1/api-keys', { params: { header: createHeaders(requestId) }, body: input })
  );
}

export async function rotateApiKey(key: ApiKey, overlapSeconds: number, idempotencyKey: string): Promise<ApiKeySecret> {
  return unwrap(
    await apiClient.POST('/api/v1/api-keys/{api_key_id}/rotate', {
      params: { path: { api_key_id: key.id }, header: mutationHeaders(key.etag, idempotencyKey) },
      body: { overlap_seconds: overlapSeconds }
    })
  );
}

export async function claimRotatedApiKeySecret(key: Pick<ApiKey, 'id'>): Promise<ClaimRotatedApiKeySecretResponse> {
  return unwrap(
    await apiClient.POST('/api/v1/api-keys/{api_key_id}/claim-rotated-secret', {
      params: { path: { api_key_id: key.id } }
    })
  );
}

export async function updateApiKey(key: ApiKey, input: UpdateApiKeyInput): Promise<ApiKeyMutation> {
  return unwrap(
    await apiClient.PATCH('/api/v1/api-keys/{api_key_id}', {
      params: { path: { api_key_id: key.id }, header: ifMatch(key.etag) },
      body: input
    })
  );
}

export async function pauseApiKey(key: Pick<ApiKey, 'id' | 'etag'>, requestId: string): Promise<ApiKeyPause> {
  return unwrap(
    await apiClient.POST('/api/v1/api-keys/{api_key_id}/pause', {
      params: { path: { api_key_id: key.id }, header: mutationHeaders(key.etag, requestId) }
    })
  );
}

export async function resumeApiKey(key: Pick<ApiKey, 'id' | 'etag'>, requestId: string): Promise<ApiKeyPause> {
  return unwrap(
    await apiClient.POST('/api/v1/api-keys/{api_key_id}/resume', {
      params: { path: { api_key_id: key.id }, header: mutationHeaders(key.etag, requestId) }
    })
  );
}

export async function getApiKeyPauseRollout(apiKeyId: string, signal?: AbortSignal): Promise<ApiKeyPauseRollout> {
  return unwrap(
    await apiClient.GET('/api/v1/api-keys/{api_key_id}/pause-rollout', {
      params: { path: { api_key_id: apiKeyId } },
      signal
    })
  );
}

export async function revokeApiKey(key: Pick<ApiKey, 'id' | 'etag'>, requestId: string): Promise<void> {
  const response = await apiClient.POST('/api/v1/api-keys/{api_key_id}/revoke', {
    params: { path: { api_key_id: key.id }, header: mutationHeaders(key.etag, requestId) }
  });
  unwrap(response);
}

export async function resetApiKeySpend(
  key: Pick<ApiKey, 'id' | 'etag'>,
  requestId: string,
  model?: string
): Promise<ResetApiKeySpendResponse> {
  return unwrap(
    await apiClient.POST('/api/v1/api-keys/{api_key_id}/reset-spend', {
      params: { path: { api_key_id: key.id }, header: mutationHeaders(key.etag, requestId) },
      body: model ? { model } : {}
    })
  );
}

export async function bulkApiKeys(
  action: BulkApiKeysAction,
  items: BulkApiKeyTarget[],
  requestId: string
): Promise<BulkApiKeysResponse> {
  return unwrap(
    await apiClient.POST('/api/v1/api-keys/bulk', {
      params: { header: { 'Idempotency-Key': requestId } },
      body: { action, items }
    })
  );
}
