import { requestNative } from '#lib/management/transport.js';
import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap, createHeaders } from '#lib/management/http.js';

export type CodeBindings = components['schemas']['ConfigurationCodeBindings'];

export function isCodeBindings(value: unknown): value is CodeBindings {
  return (
    !!value &&
    typeof value === 'object' &&
    !Array.isArray(value) &&
    Object.entries(value).every(
      ([name, bindings]: [string, unknown]) =>
        ['credentials', 'users', 'api_keys'].includes(name) &&
        (bindings === null ||
          (typeof bindings === 'object' &&
            !Array.isArray(bindings) &&
            Object.values(bindings).every((id: unknown) => typeof id === 'string')))
    )
  );
}

export type ConfigurationDocument = components['schemas']['ConfigurationDocument'];
export type ConfigurationPlan = components['schemas']['ConfigurationPlanResponse'];
export type ConfigurationPlanItem = components['schemas']['ConfigurationPlanItem'];
export type ConfigurationExport = components['schemas']['ConfigurationExportResponse'];
export type ExternalCredentialReference = components['schemas']['ExternalCredentialReference'];
export type LiteLLMImportResponse = components['schemas']['LiteLLMImportResponse'];
export type LiteLLMImportWarning = components['schemas']['LiteLLMImportWarning'];
export type LiteLLMCredentialSlot = components['schemas']['LiteLLMCredentialSlot'];
export type PortkeyImportResponse = components['schemas']['PortkeyImportResponse'];
export type PortkeyImportWarning = components['schemas']['PortkeyImportWarning'];
export type PortkeyCredentialSlot = components['schemas']['PortkeyCredentialSlot'];

export async function exportConfiguration(signal?: AbortSignal): Promise<ConfigurationExport> {
  return requestNative(apiClient, 'get', '/api/v1/configuration/export', { signal }, [
    ['document', 'providers', '*', 'configuration']
  ]);
}

export async function importLiteLLMConfiguration(yaml: string, signal?: AbortSignal): Promise<LiteLLMImportResponse> {
  return unwrap(await apiClient.POST('/api/v1/configuration/import/litellm', { body: { yaml }, signal }));
}

export async function importPortkeyConfiguration(json: string, signal?: AbortSignal): Promise<PortkeyImportResponse> {
  return unwrap(await apiClient.POST('/api/v1/configuration/import/portkey', { body: { json }, signal }));
}

export async function planConfiguration(
  document: ConfigurationDocument,
  secretBindings: Record<string, string>,
  signal?: AbortSignal,
  externalBindings?: Record<string, ExternalCredentialReference>,
  codeBindings?: CodeBindings
): Promise<ConfigurationPlan> {
  return unwrap(
    await apiClient.POST('/api/v1/configuration/plan', {
      body: {
        document,
        secret_bindings: secretBindings,
        external_credential_bindings: externalBindings,
        code_bindings: codeBindings
      },
      signal
    })
  );
}

export async function applyConfiguration(
  document: ConfigurationDocument,
  secretBindings: Record<string, string>,
  requestId: string,
  signal?: AbortSignal,
  externalBindings?: Record<string, ExternalCredentialReference>,
  codeBindings?: CodeBindings
): Promise<ConfigurationPlan> {
  return unwrap(
    await apiClient.POST('/api/v1/configuration/apply', {
      params: { header: createHeaders(requestId) },
      body: {
        document,
        secret_bindings: secretBindings,
        external_credential_bindings: externalBindings,
        code_bindings: codeBindings
      },
      signal
    })
  );
}

export function missingSecretBindings(plan: ConfigurationPlan): string[] {
  return plan.blockers.filter((item) => item.detail === 'secret_binding_required').map((item) => item.key);
}

export function grantEnrollments(plan: ConfigurationPlan): string[] {
  return plan.actions.filter((item) => item.action === 'enroll').map((item) => item.key);
}

export function pinningProviders(document: ConfigurationDocument, digest: string): string[] {
  return document.providers
    .filter(
      (provider) => provider.configuration.kind === 'plugin' && provider.configuration.profile_revision === digest
    )
    .map((provider) => provider.name);
}
