import type { MutationIntent } from '#lib/editing/mutationIntent.js';
import { readResult } from '#lib/editing/result.js';
import type { Provider } from '#lib/domain/providers/api.js';
import { declareProviderModels, discoverProviderModels, setProviderModel, type Capability } from './models.js';
import { activateProvider } from '../providers';
import { activationReceipt, type ProviderWrite } from '../providerWrite';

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
