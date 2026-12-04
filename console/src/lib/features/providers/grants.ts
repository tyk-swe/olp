import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { ensureOk, unwrap, ifMatch } from '#lib/management/http.js';
import type { Provider } from '#lib/domain/providers/api.js';

type Schemas = components['schemas'];

export type GrantEnrollment = Schemas['GrantEnrollment'];
export type GrantEnrollmentCompletion = Schemas['GrantEnrollmentCompletion'];
export type GrantEnrollmentStatus = Schemas['GrantEnrollmentStatus'];

export async function startGrantEnrollment(
  provider: Pick<Provider, 'id' | 'etag'>,
  slotId?: string
): Promise<GrantEnrollment> {
  const response = await apiClient.POST(
    '/api/v1/providers/{provider_id}/grant-enrollments',
    {
      params: {
        path: { provider_id: provider.id },
        header: ifMatch(provider.etag)
      },
      body: slotId ? { slot_id: slotId } : undefined
    }
  );
  return unwrap(response);
}

export async function continueGrantEnrollment(
  enrollment: Pick<GrantEnrollment, 'id' | 'provider_id'>,
  input: string
): Promise<GrantEnrollmentCompletion> {
  const response = await apiClient.POST(
    '/api/v1/providers/{provider_id}/grant-enrollments/{enrollment_id}/continue',
    {
      params: {
        path: {
          provider_id: enrollment.provider_id,
          enrollment_id: enrollment.id
        }
      },
      body: { input }
    }
  );
  return unwrap(response);
}

export async function pollGrantEnrollment(
  enrollment: Pick<GrantEnrollment, 'id' | 'provider_id'>
): Promise<GrantEnrollmentStatus> {
  const response = await apiClient.POST(
    '/api/v1/providers/{provider_id}/grant-enrollments/{enrollment_id}/poll',
    {
      params: {
        path: {
          provider_id: enrollment.provider_id,
          enrollment_id: enrollment.id
        }
      }
    }
  );
  return unwrap(response);
}

export async function cancelGrantEnrollment(
  enrollment: Pick<GrantEnrollment, 'id' | 'provider_id'>
): Promise<void> {
  const response = await apiClient.DELETE(
    '/api/v1/providers/{provider_id}/grant-enrollments/{enrollment_id}',
    {
      params: {
        path: {
          provider_id: enrollment.provider_id,
          enrollment_id: enrollment.id
        }
      }
    }
  );
  ensureOk(response);
}

export async function importSubscriptionCredentials(
  provider: Pick<Provider, 'id' | 'etag'>,
  credentials: string,
  profile:
    'codex-subscription' | 'claude-subscription' | 'antigravity-subscription'
): Promise<GrantEnrollmentCompletion> {
  const response = await apiClient.POST(
    profile === 'claude-subscription'
      ? '/api/v1/providers/{provider_id}/claude-import'
      : profile === 'antigravity-subscription'
        ? '/api/v1/providers/{provider_id}/antigravity-import'
        : '/api/v1/providers/{provider_id}/codex-import',
    {
      params: {
        path: { provider_id: provider.id },
        header: ifMatch(provider.etag)
      },
      body: { credentials }
    }
  );
  return unwrap(response);
}
