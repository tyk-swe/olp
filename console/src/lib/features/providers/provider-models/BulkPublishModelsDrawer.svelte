<script lang="ts">
  import { createQueries, useQueryClient } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { providerQueries, type ProviderModelInventory } from '#lib/domain/providers/api.js';
  import { catalogKeys, routeKeys } from '#lib/domain/routes/api.js';
  import { overviewKeys } from '#lib/features/overview/api.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { useMutationIntent, usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { errorMessage } from '#lib/management/http.js';
  import BulkRoutePublishPanel from '#lib/features/routes/BulkRoutePublishPanel.svelte';
  import {
    createRoutesBatch,
    type BatchCreateRoutesInput,
    type BatchRouteConflictPolicy
  } from '#lib/features/routes/api.js';
  import {
    buildBatchRouteInput,
    defaultSlugForModel,
    formatBulkPublishSummary,
    validateBulkSlugs,
    type BulkPublishCandidate,
    type SlugFormat
  } from '#lib/features/routes/bulkPublish.js';

  let {
    entries,
    onClose,
    onPublished
  }: { entries: ProviderModelInventory[]; onClose: () => void; onPublished: () => void } = $props();

  const queryClient = useQueryClient();
  const publishAction = useAction();
  const intent = useMutationIntent();
  const capture = usePrincipalLifetime(() => onClose());

  const DEFAULT_SLUG_FORMAT: SlugFormat = 'provider_prefix';
  const DEFAULT_CONFLICT_POLICY: BatchRouteConflictPolicy = 'skip_existing';

  let slugFormat = $state<SlugFormat>(DEFAULT_SLUG_FORMAT);
  let conflictPolicy = $state<BatchRouteConflictPolicy>(DEFAULT_CONFLICT_POLICY);
  let customSlugs = $state<Record<string, string>>({});

  const distinctProviderIds = $derived([...new Set(entries.map((entry) => entry.provider_id))]);
  const providerDetailQueries = createQueries(() => ({
    queries: distinctProviderIds.map((id) => ({ ...providerQueries.detail(id), notifyOnChangeProps: 'all' as const }))
  }));

  const projectByProvider = $derived<Record<string, string | null>>(
    Object.fromEntries(
      providerDetailQueries.flatMap((query) =>
        query.data ? [[query.data.id, query.data.project_id ?? null] as const] : []
      )
    )
  );
  const loaded = $derived(providerDetailQueries.every((query) => query.isSuccess));
  const loadingProviders = $derived(providerDetailQueries.some((query) => query.isPending || query.isFetching));
  const failedQuery = $derived(providerDetailQueries.find((query) => query.isError));
  const loadError = $derived(failedQuery ? errorMessage(failedQuery.error) : '');

  const candidates = $derived<BulkPublishCandidate[]>(
    entries.map((entry) => ({
      id: entry.model.id,
      providerId: entry.provider_id,
      providerName: entry.provider_name,
      providerKind: entry.provider_kind,
      upstreamModel: entry.model.upstream_model,
      displayName: entry.model.display_name,
      operations: [...new Set(entry.model.capabilities.map((capability) => capability.operation))],
      projectId: projectByProvider[entry.provider_id] ?? null
    }))
  );

  const slugs = $derived(
    Object.fromEntries(
      candidates.map((candidate) => [
        candidate.id,
        candidate.id in customSlugs
          ? customSlugs[candidate.id]
          : defaultSlugForModel(candidate.upstreamModel, slugFormat, candidate.providerName, candidate.providerKind)
      ])
    )
  );

  const bulkEntries = $derived(candidates.map((candidate) => ({ id: candidate.id, slug: slugs[candidate.id] ?? '' })));
  const errors = $derived(validateBulkSlugs(bulkEntries));
  const valid = $derived(candidates.length > 0 && Object.keys(errors).length === 0);
  const busy = $derived(publishAction.busy);
  const dirty = $derived(
    slugFormat !== DEFAULT_SLUG_FORMAT ||
      conflictPolicy !== DEFAULT_CONFLICT_POLICY ||
      candidates.some(
        (candidate) =>
          candidate.id in customSlugs &&
          customSlugs[candidate.id] !==
            defaultSlugForModel(candidate.upstreamModel, slugFormat, candidate.providerName, candidate.providerKind)
      )
  );

  function reloadFailedProviders() {
    void Promise.all(providerDetailQueries.filter((query) => query.isError).map((query) => query.refetch()));
  }

  function changeSlugFormat(next: SlugFormat) {
    slugFormat = next;
    customSlugs = {};
  }

  function editSlug(id: string, value: string) {
    customSlugs = { ...customSlugs, [id]: value };
  }

  function submit() {
    if (!loaded || !valid || busy) return;
    const current = capture();
    const input: BatchCreateRoutesInput = {
      conflict_policy: conflictPolicy,
      routes: candidates.map((candidate) =>
        buildBatchRouteInput(candidate, slugs[candidate.id] ?? '', projectByProvider[candidate.providerId] ?? null)
      )
    };
    void publishAction.run(
      () => intent.submit(input, createRoutesBatch),
      async (result) => {
        if (!current()) return;
        for (const queryKey of [routeKeys.lists, catalogKeys.root, overviewKeys.root]) {
          void queryClient.invalidateQueries({ queryKey });
        }
        notify(
          formatBulkPublishSummary({ created: result.created.map((route) => route.slug), skipped: result.skipped })
        );
        onPublished();
        onClose();
      }
    );
  }
</script>

<FormDialog
  title={`Publish ${entries.length} ${entries.length === 1 ? 'route' : 'routes'}`}
  description="Review route slugs and conflict handling before publishing all routes together."
  placement="side"
  size="wide"
  {dirty}
  {busy}
  {onClose}
>
  {#snippet children(close)}
    <div class="stack">
      <FormErrorSummary message={loadError} />
      <FormErrorSummary message={publishAction.error} />

      {#if loaded}
        <BulkRoutePublishPanel
          {candidates}
          {slugs}
          {slugFormat}
          bind:conflictPolicy
          {errors}
          busy={publishAction.busy}
          heading=""
          showProvider={distinctProviderIds.length > 1}
          onFormatChange={changeSlugFormat}
          onSlugChange={editSlug}
        />
      {:else if loadingProviders}
        <Skeleton label="Loading provider settings…" rows={3} />
      {/if}

      <div class="form-actions">
        {#if loadError}
          <Button busy={loadingProviders} disabled={loadingProviders || busy} onclick={reloadFailedProviders}>
            Reload
          </Button>
        {/if}
        <Button variant="quiet" disabled={busy} onclick={close}>Cancel</Button>
        <Button variant="primary" busy={publishAction.busy} disabled={!loaded || !valid || busy} onclick={submit}>
          {`Publish ${entries.length} ${entries.length === 1 ? 'route' : 'routes'}`}
        </Button>
      </div>
    </div>
  {/snippet}
</FormDialog>
