import { useQueryClient } from '@tanstack/svelte-query';
import { useMutationIntent, usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
import { refreshProviderReceipt } from '../providerChanges';
import { setProviderModel } from '../models/models';
import { commitProviderActivation, type ActivationProgress } from './connectionProgress';
import type { WizardOperation } from './operation.svelte';
import type { SavedProvider } from './savedProvider.svelte';

export function useWizardActivation(
  operation: WizardOperation,
  saved: SavedProvider,
  selection: () => ReadonlySet<string>,
  complete: () => void
) {
  const queryClient = useQueryClient();
  const intent = useMutationIntent();
  let progress = $state.raw<ActivationProgress>();
  usePrincipalLifetime(() => {
    progress = undefined;
  });
  return {
    retire() {
      progress = undefined;
      intent.reset();
    },
    get pending() {
      return Boolean(progress);
    },
    async activate() {
      const provider = saved.provider;
      if (!provider || operation.busy || !selection().size) return;
      await operation.run(
        'activate',
        async (isCurrent) => {
          for (const model of saved.items) {
            const enabled = selection().has(model.id);
            if (model.enabled === enabled) continue;
            const current = saved.provider;
            if (!current) return;
            const updated = await setProviderModel(current, model.id, enabled);
            if (!isCurrent()) return;
            saved.record(updated, model.id, enabled);
          }
          const current = saved.provider;
          if (!current) return;
          const attempt: ActivationProgress = progress ?? {
            input: { id: current.id, etag: current.etag },
            phase: 'pending',
            uncertain: false
          };
          progress = attempt;
          return commitProviderActivation(attempt, {
            activateIntent: intent,
            isCurrent,
            setProgress: (next) => {
              progress = next;
            }
          });
        },
        {
          accept: async (committed, isCurrent) => {
            if (!committed) return;
            const notice = `Provider activated in runtime generation ${committed.generation}.`;
            const refreshed = await refreshProviderReceipt(
              queryClient,
              { change: { kind: 'activation', id: provider.id }, notice },
              async () => {
                await saved.refetch();
                if (isCurrent()) complete();
              },
              isCurrent
            );
            if (refreshed.kind === 'refresh-failed') operation.reportRefreshFailure(refreshed.message);
          }
        }
      );
    }
  };
}
