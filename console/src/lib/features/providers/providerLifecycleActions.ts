import type { QueryClient } from '@tanstack/svelte-query';
import { errorMessage } from '#lib/management/http.js';
import type { MutationIntent } from '#lib/editing/mutationIntent.js';
import { providerKeys, type Provider } from '#lib/domain/providers/api.js';
import { activateProvider, disableProvider, isProviderInUse, probeProvider, updateProvider } from './providers';
import type { ProviderModelPage } from '#lib/features/providers/models/models.js';
import type { UpdateProviderInput } from './providers';
import { activationReady, disableNotice, probeSummary } from './providerReadiness';
import { activationReceipt, type ProviderWrite } from './providerWrite';

export async function saveDraft(
  write: ProviderWrite,
  queryClient: QueryClient,
  intent: MutationIntent,
  draft: {
    readonly overwrite: boolean;
    readonly snapshotEtag: string | null;
    readonly input: UpdateProviderInput;
    readonly version: () => number;
    readonly onSaved: (etag: string, stillDirty: boolean) => void;
  }
) {
  const current = write.writable();
  if (!current) return false;
  return write.run('save', async (isCurrent) => {
    if (!draft.snapshotEtag) throw new Error('Reload the provider before saving.');
    const submittedVersion = draft.version();
    const updated = await updateProvider(current.id, draft.overwrite ? undefined : draft.snapshotEtag, draft.input);
    if (!isCurrent()) return;
    const stillDirty = draft.version() !== submittedVersion;
    draft.onSaved(updated.etag, stillDirty);
    queryClient.setQueriesData<ProviderModelPage>({ queryKey: providerKeys.modelsOf(current.id) }, (page) =>
      page ? { ...page, provider: updated } : page
    );
    const apply = current.state === 'active' || activationReady(updated);
    if (apply) await applySavedChange(write, intent, updated, isCurrent);
    if (isCurrent())
      await write.observe(
        activationReceipt(current.id, apply ? 'Provider settings applied.' : 'Provider settings saved.'),
        isCurrent
      );
  });
}

export async function applySavedChange(
  write: ProviderWrite,
  intent: MutationIntent,
  updated: Pick<Provider, 'id' | 'etag'>,
  isCurrent: () => boolean
) {
  try {
    await intent.submit({ id: updated.id, etag: updated.etag }, activateProvider);
  } catch (error) {
    if (isCurrent()) await write.refresh();
    throw error;
  }
}

export async function probe(write: ProviderWrite, dirty: boolean) {
  const current = write.writable();
  if (!current || dirty) return false;
  return write.run('detail-probe', async (isCurrent) => {
    const { result } = await probeProvider(current);
    if (!isCurrent()) return;
    if (!result.succeeded) throw new Error(result.detail);
    await write.observe(activationReceipt(current.id, `Connection succeeded: ${probeSummary(result)}`), isCurrent);
  });
}

export async function activate(write: ProviderWrite, intent: MutationIntent, dirty: boolean) {
  const current = write.writable();
  if (!current || dirty) return false;
  return write.run('detail-activate', async (isCurrent) => {
    const submission = intent.prepare(current.id, () => ({ id: current.id, etag: current.etag }));
    const generation = await activateProvider(submission.input, submission.requestId);
    if (!isCurrent()) return;
    intent.reset();
    await write.observe(activationReceipt(current.id, `Activated in runtime generation ${generation}.`), isCurrent);
  });
}

export async function disable(
  write: ProviderWrite,
  intent: MutationIntent,
  onReferenceConflict: (message: string) => void
) {
  const current = write.writable();
  if (!current) return false;
  return write.run('detail-disable', async (isCurrent) => {
    const submission = intent.prepare(current.id, () => ({ id: current.id, etag: current.etag }));
    try {
      const generation = await disableProvider(submission.input, submission.requestId);
      if (!isCurrent()) return;
      intent.reset();
      await write.observe(activationReceipt(current.id, disableNotice(generation)), isCurrent);
    } catch (error) {
      if (!isCurrent()) return;
      if (!isProviderInUse(error)) throw error;
      onReferenceConflict(errorMessage(error));
    }
  });
}
