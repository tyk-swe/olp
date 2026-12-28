import { SvelteSet } from 'svelte/reactivity';
import { useQueryClient } from '@tanstack/svelte-query';
import { useMutationIntent, usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
import { catalogKeys, routeKeys } from '#lib/domain/routes/api.js';
import { overviewKeys } from '#lib/features/overview/api.js';
import {
  createRoute,
  createRoutesBatch,
  type BatchCreateRoutesInput,
  type BatchRouteConflictPolicy,
  type CreateRouteDraftInput
} from '#lib/features/routes/api.js';
import type { BulkPublishEntry, BulkPublishReceipt } from '#lib/features/routes/bulkPublish.js';
import { refreshProviderReceipt } from '../providerChanges';
import { MAX_BATCH_MODELS, setProviderModels } from '../models/models';
import { commitProviderActivation, type ActivationProgress } from './connectionProgress';
import type { WizardOperation } from './operation.svelte';
import type { SavedProvider } from './savedProvider.svelte';

export interface WizardBatchPublishRequest {
  entries: BulkPublishEntry[];
  conflictPolicy: BatchRouteConflictPolicy;
}

export function useWizardActivation(
  operation: WizardOperation,
  saved: SavedProvider,
  selection: () => ReadonlySet<string>,
  complete: () => void
) {
  const queryClient = useQueryClient();
  const intent = useMutationIntent();
  const publication = useMutationIntent();
  let published = $state('');
  let publishedBatch = $state.raw<BulkPublishReceipt>();
  let progress = $state.raw<ActivationProgress>();
  usePrincipalLifetime(() => {
    progress = undefined;
    published = '';
    publishedBatch = undefined;
  });
  return {
    retire() {
      progress = undefined;
      intent.reset();
      publication.reset();
    },
    get pending() {
      return Boolean(progress);
    },
    get activated() {
      return progress?.phase === 'committed';
    },
    get published() {
      return published;
    },
    get publishedBatch() {
      return publishedBatch;
    },
    async activate(publish?: string | WizardBatchPublishRequest) {
      const provider = saved.provider;
      if (!provider || operation.busy || !selection().size) return;
      const singleSlug = typeof publish === 'string' ? publish : undefined;
      const batchRequest = typeof publish === 'object' ? publish : undefined;
      const singleModelId = singleSlug && selection().size === 1 ? [...selection()][0] : undefined;
      if (singleSlug && !singleModelId) return;
      if (batchRequest && !batchRequest.entries.length) return;
      await operation.run(
        'activate',
        async (isCurrent) => {
          if (progress?.phase === 'committed') return progress;
          const toEnable: string[] = [];
          const toDisable: string[] = [];
          for (const model of saved.items) {
            const enabled = selection().has(model.id);
            if (model.enabled === enabled) continue;
            if (enabled) toEnable.push(model.id);
            else toDisable.push(model.id);
          }
          for (const [modelIds, enabled] of [
            [toEnable, true],
            [toDisable, false]
          ] as const) {
            for (let i = 0; i < modelIds.length; i += MAX_BATCH_MODELS) {
              const current = saved.provider;
              if (!current) return;
              const chunk = modelIds.slice(i, i + MAX_BATCH_MODELS);
              const updated = await setProviderModels(current, chunk, enabled);
              if (!isCurrent()) return;
              saved.record(updated, chunk, enabled);
            }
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
              saved.refetch,
              isCurrent
            );
            if (refreshed.kind === 'refresh-failed') return operation.reportRefreshFailure(refreshed.message);
            if (refreshed.kind !== 'refreshed' || !isCurrent()) return;
            if (singleSlug && singleModelId) {
              const model = refreshed.value.items.find((item) => item.id === singleModelId);
              if (!model?.enabled || !model.capabilities.length || refreshed.value.provider.pending_activation) {
                return operation.report('Review the active model and its capabilities before publishing a route.');
              }
              const operations = [...new SvelteSet(model.capabilities.map((capability) => capability.operation))];
              const input: CreateRouteDraftInput = {
                slug: singleSlug,
                project_id: provider.project_id,
                operations,
                max_attempts: 2,
                overall_timeout_ms: 120000,
                targets: [
                  {
                    provider_id: provider.id,
                    provider_model: model.upstream_model,
                    priority: 1,
                    weight: 100,
                    timeout_ms: 60000
                  }
                ]
              };
              await publication.submit(input, createRoute);
              if (!isCurrent()) return;
              published = singleSlug;
              publishedBatch = undefined;
              for (const queryKey of [routeKeys.lists, catalogKeys.root, overviewKeys.root]) {
                void queryClient.invalidateQueries({ queryKey });
              }
            } else if (batchRequest) {
              if (refreshed.value.provider.pending_activation) {
                return operation.report('Review the active provider before publishing routes.');
              }
              const routes: CreateRouteDraftInput[] = [];
              for (const entry of batchRequest.entries) {
                const model = refreshed.value.items.find((item) => item.id === entry.id);
                if (!model?.enabled || !model.capabilities.length) {
                  return operation.report(
                    'Review all selected models and their capabilities before publishing routes.'
                  );
                }
                const operations = [...new SvelteSet(model.capabilities.map((capability) => capability.operation))];
                routes.push({
                  slug: entry.slug.trim(),
                  project_id: provider.project_id,
                  operations,
                  max_attempts: 2,
                  overall_timeout_ms: 120000,
                  targets: [
                    {
                      provider_id: provider.id,
                      provider_model: model.upstream_model,
                      priority: 1,
                      weight: 100,
                      timeout_ms: 60000
                    }
                  ]
                });
              }
              const input: BatchCreateRoutesInput = { routes, conflict_policy: batchRequest.conflictPolicy };
              const result = await publication.submit(input, createRoutesBatch);
              if (!isCurrent()) return;
              published = '';
              publishedBatch = {
                created: result.created.map((route) => route.slug),
                skipped: result.skipped,
                generation: result.runtime_generation?.sequence
              };
              for (const queryKey of [routeKeys.lists, catalogKeys.root, overviewKeys.root]) {
                void queryClient.invalidateQueries({ queryKey });
              }
            }
            complete();
          }
        }
      );
    }
  };
}
