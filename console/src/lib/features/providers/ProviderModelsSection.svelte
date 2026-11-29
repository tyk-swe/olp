<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { providerKeys } from '#lib/domain/providers/providerKeys.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';

  import { resolve } from '$app/paths';
  import { createQuery } from '@tanstack/svelte-query';
  import { errorMessage, isEtagMismatch } from '#lib/management/http.js';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import { formatDate } from '#lib/format.js';
  import {
    getProviderCapabilityOptions,
    type CapabilityCertification,
    type CapabilityDeclaration,
    type ProviderModel
  } from '#lib/features/providers/models.js';
  import type { Provider } from '#lib/domain/providers/api.js';
  import { declaresModels } from '#lib/features/providers/profiles.js';
  import { listProviderProfiles } from '#lib/features/providers/providerProfiles.js';
  import { cursorPaginationProps } from '#lib/listing/pagination.js';
  import CapabilityReview from '#lib/features/providers/CapabilityReview.svelte';
  import CatalogSuggestions from '#lib/features/providers/CatalogSuggestions.svelte';
  import ProviderListingComparison from '#lib/features/providers/ProviderListingComparison.svelte';
  import {
    activationReady,
    DISABLED_EDIT_NOTE,
    providerDisabled
  } from '#lib/features/providers/providerReadiness.js';
  import type { ProviderEditor } from './providerEditor.svelte';

  let { current, editor }: { current: Provider; editor: ProviderEditor } =
    $props();
  const editorView = $derived(editor.view);
  const busy = $derived(editorView.busy);
  const canManage = $derived(editor.canManage);
  const refreshPending = $derived(editorView.refreshPending);
  const modelSnapshot = $derived(editor.snapshot.data);
  const loading = $derived(editor.snapshot.isPending);
  const error = $derived(editor.snapshot.error);
  const reloadVersion = $derived(editorView.reloadVersion);
  const pageState = $derived(editor.modelPageState);
  let manualModelNames = $state('');
  let certificationResults = $state<Record<string, CapabilityCertification>>(
    {}
  );
  let previousProviderEtag = $state('');
  usePrincipalLifetime(() => {
    manualModelNames = '';
    certificationResults = {};
  });
  // Discovery, manual declaration and capability review all fail with the same
  // 409 on a disabled provider, so they stay locked until it is a draft again.
  const editingLocked = $derived(providerDisabled(current));
  const profiles = createQuery(() => ({
    queryKey: providerKeys.profiles(),
    queryFn: ({ signal }) => listProviderProfiles(signal)
  }));
  // A plugin profile without model discovery has no upstream model list; the
  // operator declares models.
  const declared = $derived(
    declaresModels(current.configuration, profiles.data)
  );

  const capabilityOptions = createQuery(() => ({
    queryKey: providerKeys.capabilityOptions(current.configuration.kind),
    queryFn: ({ signal }) =>
      getProviderCapabilityOptions(current.configuration.kind, signal)
  }));
  const visibleModelPage = $derived(modelSnapshot);
  $effect(() => {
    if (isEtagMismatch(error)) editor.markConflict();
  });

  $effect(() => {
    if (current.etag === previousProviderEtag) return;
    previousProviderEtag = current.etag;
    certificationResults = {};
  });

  async function discover() {
    if (!canManage || editingLocked || refreshPending) return;
    if (await editor.discoverModels()) certificationResults = {};
  }

  async function declareModels() {
    if (!canManage || editingLocked || refreshPending) return;
    const submitted = manualModelNames;
    if (await editor.declareModels(submitted)) {
      if (manualModelNames === submitted) manualModelNames = '';
      certificationResults = {};
    }
  }

  async function reviewModel(
    provider: Provider,
    model: ProviderModel,
    enabled: boolean,
    capabilities: CapabilityDeclaration[]
  ) {
    const confirmed = await editor.reviewModel(
      provider,
      model.id,
      enabled,
      capabilities
    );
    if (confirmed) certificationResults = {};
    return Boolean(confirmed);
  }

  async function certifyModel(provider: Provider, modelId: string) {
    const result = await editor.certifyModel(provider, modelId);
    if (result)
      certificationResults = { ...certificationResults, [modelId]: result };
  }
</script>

<section class="card stack-card" aria-labelledby="models-heading">
  <div class="heading">
    <h2 id="models-heading">Models and capabilities</h2>
    <a class="button button-secondary button-sm" href={resolve('models')}>
      Inventory view
    </a>
  </div>
  {#if refreshPending}<Callout tone="warning">
      The model change succeeded. Refresh the view before another change.
      {#snippet actions()}<button
          type="button"
          class="button button-secondary button-sm"
          disabled={Boolean(busy)}
          onclick={editor.retryRefresh}
        >
          Retry refresh
        </button>{/snippet}
    </Callout>{/if}
  <div class="discovery-row">
    <p class="section-help">
      {#if declared}This plugin profile has no upstream model list. Rechecking
        probes every declared model, and you can declare more below.{:else}Refresh
        the model list from the upstream API. The server reconciles existing
        certifications.{/if}
    </p>
    <button
      class="button button-secondary"
      type="button"
      onclick={discover}
      aria-busy={busy === 'detail-discover'}
      disabled={!canManage || Boolean(busy) || refreshPending || editingLocked}
    >
      {busy === 'detail-discover'
        ? 'Discovering…'
        : declared
          ? 'Recheck declared models'
          : 'Run upstream discovery'}
    </button>
  </div>
  {#if editingLocked}<p class="read-only-note">{DISABLED_EDIT_NOTE}</p>{/if}
  <ProviderListingComparison {current} {editor} />
  <CatalogSuggestions {current} {editor} locked={editingLocked} />
  {#if canManage && !editingLocked && (declared || current.configuration.kind === 'openai_compatible')}<Advanced
      label="Manual model identifiers"
      open={declared}
    >
      <p class="section-help">
        {declared
          ? 'Declare the upstream models this plugin provider serves.'
          : 'Use only if this compatible endpoint has no list API.'} Models remain
        disabled until capability review.
      </p>
      <div class="form-field">
        <label for="manual-models-detail">Upstream model identifiers</label>
        <textarea
          id="manual-models-detail"
          class="mono"
          bind:value={manualModelNames}
          placeholder="model-a
model-b"></textarea>
      </div>
      <button
        class="button button-secondary declare"
        type="button"
        onclick={declareModels}
        aria-busy={busy === 'detail-declare'}
        disabled={!canManage || Boolean(busy)}
      >
        {busy === 'detail-declare' ? 'Adding…' : 'Add identifiers for review'}
      </button>
    </Advanced>{/if}
  {#if error}<Callout tone="danger">
      {errorMessage(error)}
      {#if visibleModelPage}The last loaded model page remains available below.{/if}
      {#snippet actions()}<button
          class="button button-secondary button-sm"
          type="button"
          onclick={() => editor.snapshot.refetch()}
        >
          Retry
        </button>{/snippet}
    </Callout>
  {/if}

  {#if current.model_count === 0}
    <EmptyState title="No models yet">
      Run discovery or declare model identifiers to add them.
    </EmptyState>
  {:else if loading && !visibleModelPage}
    <Skeleton label="Loading models…" />
  {:else if visibleModelPage}
    {@const modelPage = visibleModelPage}
    <ScrollTable
      label="Discovered models"
      busy={editor.snapshot.isPlaceholderData}
    >
      <table class="data-table">
        <thead>
          <tr><th>Model</th><th>Capability review</th></tr>
        </thead><tbody>
          {#each modelPage.items as model (model.id)}<tr>
              <td>
                <strong>{model.display_name}</strong><br /><code>
                  {model.upstream_model}
                </code>{#if model.discovered_at}<br /><small class="muted">
                    Discovered {formatDate(model.discovered_at)}
                  </small>{/if}
              </td><td>
                <CapabilityReview
                  {model}
                  providerEtag={modelPage.provider.etag}
                  options={capabilityOptions.data?.capabilities ?? []}
                  optionsPending={capabilityOptions.isPending}
                  optionsError={capabilityOptions.isError}
                  disabled={!canManage ||
                    Boolean(busy) ||
                    refreshPending ||
                    editingLocked}
                  {reloadVersion}
                  certification={certificationResults[model.id]}
                  onSave={(enabled, capabilities, providerEtag) =>
                    reviewModel(
                      { ...modelPage.provider, etag: providerEtag },
                      model,
                      enabled,
                      capabilities
                    )}
                />
                <div class="certification-action">
                  <button
                    class="button button-secondary button-sm"
                    type="button"
                    onclick={() => certifyModel(modelPage.provider, model.id)}
                    aria-busy={busy === `certify-${model.id}`}
                    disabled={!canManage ||
                      Boolean(busy) ||
                      refreshPending ||
                      editingLocked ||
                      !model.capabilities.length}
                  >
                    {busy === `certify-${model.id}`
                      ? 'Server-certifying…'
                      : 'Server-certify capabilities'}
                  </button>
                  {#if certificationResults[model.id]}{@const result =
                      certificationResults[model.id]}<span
                      class={[
                        'badge',
                        result.status === 'succeeded' ? 'success' : 'warning'
                      ]}
                    >
                      {result.certified_count}/{result.attempted_count} certified
                    </span>{/if}
                </div>
              </td>
            </tr>{/each}
        </tbody>
      </table>
    </ScrollTable>
    <CursorPagination
      {...cursorPaginationProps(
        pageState,
        editor.snapshot.isPlaceholderData ? null : modelPage.nextCursor
      )}
      label="Provider model pages"
    />
  {/if}
  {#if !editingLocked && !activationReady(current)}<p class="section-help">
      Each capability needs a fresh certification run by the server. After your
      last change or certification, test the completed draft before activating
      it.
    </p>{/if}
</section>

<style>
  .heading,
  .discovery-row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: var(--space);
  }
  .discovery-row p {
    flex: 1 1 18rem;
  }
  .declare {
    justify-self: start;
  }
  td {
    vertical-align: top;
  }
  .certification-action {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-tight);
    margin-top: 0.75rem;
    padding-top: 0.75rem;
    border-top: 1px solid var(--border-hairline);
  }
  code {
    font-size: var(--text-caption);
  }
</style>
