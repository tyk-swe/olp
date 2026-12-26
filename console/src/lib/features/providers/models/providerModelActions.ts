import type { MutationIntent } from '#lib/editing/mutationIntent.js';
import { readResult } from '#lib/editing/result.js';
import { errorMessage } from '#lib/management/http.js';
import { getProvider, type Provider, type ProviderModelInventory } from '#lib/domain/providers/api.js';
import {
  declareProviderModels,
  discoverProviderModels,
  setProviderModel,
  setProviderModels,
  type Capability
} from './models.js';
import { activateProvider } from '../providers';
import { activationReceipt, type ProviderWrite } from '../providerWrite';

const MAX_BATCH_MODELS = 64;

export type BatchModelFailure = { providerId: string; providerName: string; message: string };

export type BatchModelChangeResult = {
  updatedModelIds: string[];
  appliedCount: number;
  savedCount: number;
  pendingActivationCount: number;
  failures: BatchModelFailure[];
  notice: string | null;
  error: string | null;
};

export async function discoverModels(write: ProviderWrite, names?: string[]) {
  const current = write.writable();
  if (!current) return;
  return write.run('detail-discover', async (isCurrent) => {
    const updated = names ? await declareProviderModels(current, names) : await discoverProviderModels(current);
    if (!isCurrent()) return;
    await write.observe(
      activationReceipt(
        current.id,
        updated.model_count ? 'Models refreshed.' : 'No models found. Add models manually.'
      ),
      isCurrent
    );
    return true;
  });
}

export async function applyModelChange(
  provider: Provider,
  id: string,
  enabled: boolean,
  intent: MutationIntent,
  isCurrent: () => boolean,
  capabilities?: Capability[]
) {
  const updated = await setProviderModel(provider, id, enabled, capabilities);
  const subject = capabilities ? 'Model capabilities' : 'Model eligibility';
  if (!isCurrent()) return;
  if (provider.state !== 'active') return activationReceipt(provider.id, `${subject} saved.`);
  if (provider.pending_activation)
    return {
      ...activationReceipt(provider.id, `${subject} saved. Use Save & apply in Settings to publish pending changes.`),
      followUp: true
    };
  await intent.submit({ id: updated.id, etag: updated.etag }, activateProvider);
  return activationReceipt(provider.id, `${subject} applied.`);
}

function modelCountLabel(count: number): string {
  return `${count} ${count === 1 ? 'model' : 'models'}`;
}

function formatBatchNotice(
  enabled: boolean,
  appliedCount: number,
  savedCount: number,
  pendingActivationCount: number
): string | null {
  const total = appliedCount + savedCount + pendingActivationCount;
  if (total === 0) return null;
  const verb = enabled ? 'Enabled' : 'Disabled';
  if (appliedCount === total) {
    return `${verb} ${modelCountLabel(appliedCount)}.`;
  }
  if (pendingActivationCount === total) {
    return `Saved eligibility for ${modelCountLabel(pendingActivationCount)}. Use Save & apply in Settings to publish pending changes.`;
  }
  if (savedCount === total) {
    return `Saved eligibility for ${modelCountLabel(savedCount)}.`;
  }
  const parts: string[] = [];
  if (appliedCount > 0) parts.push(`${verb.toLowerCase()} ${modelCountLabel(appliedCount)}`);
  if (savedCount + pendingActivationCount > 0) {
    parts.push(`saved ${modelCountLabel(savedCount + pendingActivationCount)}`);
  }
  const summary = parts.join(' and ');
  const capitalized = `${summary.charAt(0).toUpperCase()}${summary.slice(1)}.`;
  return pendingActivationCount > 0
    ? `${capitalized} Use Save & apply in Settings to publish pending changes.`
    : capitalized;
}

export async function applyBatchModelChange(
  entries: Pick<ProviderModelInventory, 'provider_id' | 'provider_name' | 'model'>[],
  enabled: boolean,
  intent: MutationIntent,
  isCurrent: () => boolean
): Promise<BatchModelChangeResult | undefined> {
  const grouped = new Map<string, { providerName: string; modelIds: string[] }>();
  for (const entry of entries) {
    let group = grouped.get(entry.provider_id);
    if (!group) {
      group = { providerName: entry.provider_name, modelIds: [] };
      grouped.set(entry.provider_id, group);
    }
    if (!group.modelIds.includes(entry.model.id)) {
      group.modelIds.push(entry.model.id);
    }
  }

  const updatedModelIds: string[] = [];
  const failures: BatchModelFailure[] = [];
  let appliedCount = 0;
  let savedCount = 0;
  let pendingActivationCount = 0;

  for (const [providerId, group] of grouped) {
    if (!isCurrent()) return undefined;
    try {
      let provider = await getProvider(providerId);
      if (!isCurrent()) return undefined;
      const active = provider.state === 'active';
      const shouldActivate = active && !provider.pending_activation;
      for (let i = 0; i < group.modelIds.length; i += MAX_BATCH_MODELS) {
        const chunk = group.modelIds.slice(i, i + MAX_BATCH_MODELS);
        provider = await setProviderModels(provider, chunk, enabled);
        if (!isCurrent()) return undefined;
        // Each PATCH commits independently of later chunks and activation.
        updatedModelIds.push(...chunk);
        if (active) pendingActivationCount += chunk.length;
        else savedCount += chunk.length;
      }
      if (shouldActivate) {
        await intent.submit({ id: provider.id, etag: provider.etag }, activateProvider);
        if (!isCurrent()) return undefined;
        pendingActivationCount -= group.modelIds.length;
        appliedCount += group.modelIds.length;
      }
    } catch (cause) {
      if (!isCurrent()) return undefined;
      failures.push({
        providerId,
        providerName: group.providerName,
        message: errorMessage(cause, 'Could not update model eligibility.')
      });
    }
  }

  const notice = formatBatchNotice(enabled, appliedCount, savedCount, pendingActivationCount);
  const error =
    failures.length > 0 ? failures.map((failure) => `${failure.providerName}: ${failure.message}`).join(' ') : null;

  return { updatedModelIds, appliedCount, savedCount, pendingActivationCount, failures, notice, error };
}

export function toggleModel(write: ProviderWrite, intent: MutationIntent, id: string, enabled: boolean) {
  const provider = write.writable();
  if (!provider) return;
  return write.run('toggle-model', async (isCurrent) => {
    const result = await readResult(() => applyModelChange(provider, id, enabled, intent, isCurrent));
    if (!isCurrent()) return;
    if (!result.ok) {
      await write.refresh();
      throw result.error;
    }
    if (result.value) await write.observe(result.value, isCurrent);
  });
}
