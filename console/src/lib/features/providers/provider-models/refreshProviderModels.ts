import type { QueryClient } from '@tanstack/svelte-query';
import { notify } from '#lib/components/toasts.svelte.js';
import { getProvider, providerKeys } from '#lib/domain/providers/api.js';
import type { useAction } from '#lib/editing/action.svelte.js';
import { overviewKeys } from '#lib/features/overview/api.js';
import { errorMessage } from '#lib/management/http.js';
import { discoverProviderModels } from '../models/models.js';

export type RefreshProviderModelsOptions = {
  action: Pick<ReturnType<typeof useAction>, 'run'>;
  queryClient: Pick<QueryClient, 'invalidateQueries'>;
  providerId: string;
  isCurrent: () => boolean;
  key: string;
  onSuccess?: () => void;
};

export async function refreshProviderModels({
  action,
  queryClient,
  providerId,
  isCurrent,
  key,
  onSuccess
}: RefreshProviderModelsOptions): Promise<boolean> {
  return action.run(
    async () => {
      const provider = await getProvider(providerId);
      if (!isCurrent()) return;
      return discoverProviderModels(provider);
    },
    async (updated) => {
      if (!updated || !isCurrent()) return;
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: providerKeys.summaries }),
        queryClient.invalidateQueries({ queryKey: providerKeys.modelCatalog }),
        queryClient.invalidateQueries({ queryKey: providerKeys.modelsOf(providerId) }),
        queryClient.invalidateQueries({ queryKey: overviewKeys.root })
      ]);
      if (!isCurrent()) return;
      notify(updated.model_count ? 'Models refreshed.' : 'No models found. Add models manually.');
      onSuccess?.();
    },
    { key, failure: (error) => errorMessage(error, 'Models could not be refreshed.') }
  );
}
