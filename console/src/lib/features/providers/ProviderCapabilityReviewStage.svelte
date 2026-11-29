<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import type {
    CapabilityCertification,
    CapabilityDeclaration,
    ProviderModel
  } from '#lib/features/providers/models.js';
  import type { Provider } from '#lib/domain/providers/api.js';
  import {
    cursorPaginationProps,
    type CursorHistory
  } from '#lib/listing/pagination.js';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import { formatDate } from '#lib/format.js';
  import CapabilityReview from '#lib/features/providers/CapabilityReview.svelte';

  let {
    provider,
    models,
    modelsPending,
    modelsError,
    capabilityOptions,
    optionsPending,
    optionsError,
    busy,
    reloadVersion,
    certificationResults,
    pagination,
    nextCursor,
    onSave,
    onCertify,
    onRetryModels
  }: {
    provider: Provider;
    models: ProviderModel[];
    modelsPending: boolean;
    modelsError: boolean;
    capabilityOptions: CapabilityDeclaration[];
    optionsPending: boolean;
    optionsError: boolean;
    busy: string;
    reloadVersion: number;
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
    onRetryModels: () => void;
  } = $props();

  const disabled = $derived(Boolean(busy));
</script>

<h2 id="capability-heading">Review model capabilities</h2>
<p class="description">
  Your review is recorded as <code>declared</code>. Every native and compatible
  capability tuple also needs server certification for this exact draft.
</p>
{#if modelsError}
  <Callout tone="danger">
    The discovered models could not be loaded.
    {#snippet actions()}<button
        class="button button-secondary button-sm"
        type="button"
        onclick={onRetryModels}
      >
        Retry
      </button>{/snippet}
  </Callout>
{:else if modelsPending}
  <Skeleton label="Loading discovered models…" />
{:else if !models.length && pagination.history.length === 0}
  <EmptyState title="No models to review">
    Run discovery again, or declare upstream model identifiers.
  </EmptyState>
{:else}
  <ScrollTable label="Models to review">
    <table class="data-table">
      <thead><tr><th>Model</th><th>Explicit capability review</th></tr></thead>
      <tbody>
        {#each models as model (model.id)}
          <tr>
            <td>
              <strong>{model.display_name}</strong><br />
              <code>{model.upstream_model}</code>
              {#if model.discovered_at}<br /><small class="discovered">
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
                {reloadVersion}
                certification={certificationResults[model.id]}
                onSave={(enabled, capabilities, providerEtag) =>
                  onSave(model.id, enabled, capabilities, providerEtag)}
              />
              <div class="certification-action">
                <button
                  class="button button-secondary button-sm"
                  type="button"
                  onclick={() => onCertify(model.id)}
                  aria-busy={busy === `certify-${model.id}`}
                  disabled={disabled || !model.capabilities.length}
                >
                  {busy === `certify-${model.id}`
                    ? 'Server-certifying…'
                    : 'Server-certify capabilities'}
                </button>
                {#if certificationResults[model.id]}
                  {@const certification = certificationResults[model.id]}
                  <span
                    class="badge {certification.status === 'succeeded'
                      ? 'success'
                      : 'warning'}"
                  >
                    {certification.certified_count}/{certification.attempted_count}
                    certified
                  </span>
                {/if}
              </div>
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  </ScrollTable>
  <CursorPagination
    {...cursorPaginationProps(pagination, nextCursor)}
    label="Provider wizard model pages"
  />
{/if}

<style>
  h2 {
    margin-bottom: 0.5rem;
  }

  .description {
    color: var(--foreground-muted);
  }

  .discovered {
    color: var(--foreground-muted);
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
