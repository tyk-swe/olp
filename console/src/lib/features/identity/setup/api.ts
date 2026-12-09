import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { invalidResponseProblem, unwrap } from '#lib/management/http.js';
import { sessionResult } from '#lib/session/api.js';

type Schemas = components['schemas'];

export type SetupStatus = Schemas['SetupStatus'];
export type CreateOwnerInput = Schemas['SetupRequest'];

type SetupUser = Schemas['UserResponse'] & {
  role: 'owner';
  access_scope: 'global';
  operations: readonly Schemas['ManagementOperation'][];
};

export type CreateOwnerResponse = Omit<Schemas['SessionResponse'], 'user'> & { user: SetupUser };

export async function getSetupStatus(signal?: AbortSignal): Promise<SetupStatus> {
  const { data, error, response } = await apiClient.GET('/api/v1/setup/status', { signal });
  const value = unwrap({ data, error, response });
  if (typeof value?.setup_required !== 'boolean' || typeof value.bootstrap_token_configured !== 'boolean') {
    throw invalidResponseProblem('The setup status response is invalid');
  }
  return value;
}

export async function createOwner(
  input: CreateOwnerInput,
  setupToken: string,
  signal?: AbortSignal
): Promise<CreateOwnerResponse> {
  const { data, error, response } = await apiClient.POST('/api/v1/setup', {
    // The one-time setup token is intentionally sent only as a sensitive
    // request header; it is never included in the JSON owner contract or
    // persisted by the console.
    params: { header: { 'X-OLP-Setup-Token': setupToken } },
    body: input,
    signal
  });
  const session = sessionResult({ data, error, response });
  const { role, access_scope } = session.user;
  if (role !== 'owner' || access_scope !== 'global') throw invalidResponseProblem('The setup response is invalid');
  return { ...session, user: { ...session.user, role, access_scope } };
}
