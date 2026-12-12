<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import type {
    CapabilityCertification,
    CapabilityDeclaration,
    ProviderModelPage
  } from '#lib/features/providers/models/models.js';
  import type { Provider } from '#lib/domain/providers/api.js';
  import type { CursorHistory } from '#lib/listing/pagination.js';
  import { formatDate } from '#lib/format.js';
  import CapabilityReview from '#lib/features/providers/models/CapabilityReview.svelte';
  import type { CapabilityDrafts } from '#lib/features/providers/models/capabilityDrafts.js';

  type ModelsQuery = {
    data?: ProviderModelPage;
    isPending: boolean;
    isError: boolean;
    isFetching: boolean;
    error: unknown;
    refetch: () => Promise<unknown>;
  };

  let {
    provider,
    modelsQuery,
    capabilityOptions,
    optionsPending,
    optionsError,
    busy,
    drafts,
    certificationResults,
    pagination,
    nextCursor,
    onSave,
    onCertify
  }: {
    provider: Provider;
    modelsQuery: ModelsQuery;
    capabilityOptions: CapabilityDeclaration[];
    optionsPending: boolean;
    optionsError: boolean;
    busy: string;
    drafts: CapabilityDrafts;
    certificationResults: Readonly<Record<string, CapabilityCertification>>;
    pagination: CursorHistory;
    nextCursor: string | null | undefined;
    onSave: (
      modelId: string,
      enabled: boolean,
      capabilities: CapabilityDeclaration[],
      providerEtag: string
    ) => Promise<boolean>;
    onCertify: (modelId: string) => void | Promise<void>;
  } = $props();

  const disabled = $derived(Boolean(busy));
  const modelsEmpty = $derived(!modelsQuery.data?.items.length && pagination.history.length === 0);
</script>

<h2 id="capability-heading">Review model capabilities</h2>
<p class="muted">
  Your review is recorded as <code>declared</code>. Every native and compatible capability tuple also needs server
  certification for this exact draft.
</p>
<QueryTable
  query={modelsQuery}
  rows={modelsQuery.data?.items}
  key={(model) => model.id}
  label="Models to review"
  loading="Loading discovered models…"
  failure="The discovered models could not be loaded."
  retryLabel="Retry"
  busy={false}
  emptyWhen={modelsEmpty}
  emptyTitle="No models to review"
  emptyText="Run discovery again, or declare upstream model identifiers."
  columns={['Model', 'Explicit capability review']}
  pages={modelsEmpty ? undefined : { state: pagination, next: nextCursor, label: 'Provider wizard model pages' }}
>
  {#snippet row(model)}
    <td>
      <strong>{model.display_name}</strong><br />
      <code>{model.upstream_model}</code>
      {#if model.discovered_at}<br /><small class="muted">
          Discovered {formatDate(model.discovered_at)}
        </small>{/if}
    </td>
    <td>
      <CapabilityReview
        {model}
        providerEtag={provider.etag}
        options={capabilityOptions}
        {optionsPending}
        {optionsError}
        {disabled}
        {drafts}
        certification={certificationResults[model.id]}
        onSave={(enabled, capabilities, providerEtag) => onSave(model.id, enabled, capabilities, providerEtag)}
      />
      <div class="certification-action">
        <Button
          small
          onclick={() => onCertify(model.id)}
          busy={busy === `certify-${model.id}`}
          disabled={disabled || !model.capabilities.length}
        >
          {busy === `certify-${model.id}` ? 'Server-certifying…' : 'Server-certify capabilities'}
        </Button>
        {#if certificationResults[model.id]}
          {@const certification = certificationResults[model.id]}
          <span class="badge {certification.status === 'succeeded' ? 'success' : 'warning'}">
            {certification.certified_count}/{certification.attempted_count}
            certified
          </span>
        {/if}
      </div>
    </td>
  {/snippet}
</QueryTable>

<style>
  h2 {
    margin-bottom: 0.5rem;
  }

  .certification-action {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.625rem;
    margin-top: 0.75rem;
    padding-top: 0.75rem;
    border-top: 1px solid var(--border-hairline);
  }

  code {
    font-size: var(--text-control-sm);
  }
</style>
