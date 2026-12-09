<script lang="ts">
  import { createQuery, keepPreviousData } from '@tanstack/svelte-query';
  import { cursorPaginationProps, emptyCursorHistory } from '#lib/listing/pagination.js';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import Dialog from '#lib/components/Dialog.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import type { ProviderKindCapability } from '#lib/domain/providers/api.js';
  import { providerKeys } from '#lib/domain/providers/providerKeys.js';
  import { getProviderRevision, listProviderRevisionModelPage } from './revisions.js';
  import { formatDate, stateLabel, stateTitle } from '#lib/format.js';

  let {
    providerId,
    viewed,
    spec,
    onClose
  }: {
    providerId: string;
    viewed: { id: string; revision: number };
    spec: ProviderKindCapability | undefined;
    onClose: () => void;
  } = $props();

  const modelPagination = $state(emptyCursorHistory());
  const revisionDetail = createQuery(() => ({
    queryKey: providerKeys.revision(providerId, viewed.id),
    queryFn: ({ signal }) => getProviderRevision(providerId, viewed.id, signal)
  }));
  const revisionModels = createQuery(() => ({
    queryKey: providerKeys.revisionModels(providerId, viewed.id, modelPagination.cursor),
    queryFn: ({ signal }) => listProviderRevisionModelPage(providerId, viewed.id, modelPagination.cursor, signal),
    placeholderData: keepPreviousData
  }));
</script>

<Dialog
  title={`Revision ${viewed.revision}`}
  description="Configuration and model inventory captured when this revision was activated. Credential material is never returned."
  size="wide"
  {onClose}
>
  <QueryView query={revisionDetail} loading="Loading revision…">
    {#if revisionDetail.data}
      {@const detail = revisionDetail.data}
      {@const rows = [
        ['Name', detail.name],
        ['Connector', spec?.label ?? stateLabel(detail.configuration.kind)],
        [
          'Authentication',
          spec?.auth_modes.find((auth) => auth.mode === detail.configuration.auth_mode)?.label ??
            stateLabel(detail.configuration.auth_mode)
        ],
        ['Endpoint', detail.configuration.endpoint ?? 'Connector default'],
        ['Cloud region', detail.configuration.cloud_region ?? 'Not set'],
        ['Cloud project', detail.configuration.cloud_project ?? 'Not set'],
        ['Deployment', detail.configuration.deployment ?? 'Not set'],
        ['API version', detail.configuration.api_version ?? 'Not set'],
        ['Models', `${detail.model_count} total, ${detail.enabled_model_count} enabled`],
        ['Capabilities', `${detail.capability_count} total, ${detail.certified_capability_count} certified`],
        ['Connector available', detail.connector_ready ? 'Yes' : 'No'],
        [
          'Credential',
          detail.historical_credential_version == null
            ? 'Workload identity'
            : `Version ${detail.historical_credential_version}`
        ]
      ]}
      <dl class="detail-list">
        {#each rows as [label, value] (label)}<dt>{label}</dt>
          <dd>{value}</dd>{/each}
        <dt>Activated</dt>
        <dd>
          {formatDate(detail.activated_at)} by
          <code>{detail.activated_by}</code>
        </dd>
        <dt>Source ETag</dt>
        <dd><code>{detail.source_etag}</code></dd>
      </dl>
    {/if}
  </QueryView>

  <h3 class="models-heading">Models and capabilities</h3>
  <QueryView
    query={revisionModels}
    loading="Loading revision models…"
    updating={revisionModels.isPlaceholderData}
    emptyWhen={!revisionModels.data?.items.length && modelPagination.history.length === 0}
  >
    {#snippet empty()}<EmptyState title="No models in this revision" />{/snippet}
    <ul class="revision-models">
      {#each revisionModels.data?.items ?? [] as model (model.id)}<li>
          <div class="revision-model-name">
            <strong>{model.display_name}</strong>
            <code>{model.upstream_model}</code>
            <span class={['badge', model.enabled ? 'success' : 'warning']}>
              {model.enabled ? 'Enabled' : 'Not enabled'}
            </span>
          </div>
          {#if model.discovered_at}<small class="muted">
              Discovered {formatDate(model.discovered_at)}
            </small>{/if}
          <div class="revision-capabilities">
            {#each model.capabilities as capability (`${capability.operation}-${capability.surface}-${capability.mode}`)}<span
                class={['badge', capability.source === 'certified' ? 'success' : 'warning']}
              >
                <code>
                  {capability.operation}/{capability.surface}/{capability.mode}
                </code>
                {stateTitle(capability.source)}{#if capability.certified_at}
                  {formatDate(capability.certified_at)}{/if}
              </span>{:else}<span class="muted"> No capabilities recorded. </span>{/each}
          </div>
        </li>{/each}
    </ul>
    <CursorPagination
      {...cursorPaginationProps(
        modelPagination,
        revisionModels.isPlaceholderData ? null : revisionModels.data?.nextCursor
      )}
      label="Revision model pages"
    />
  </QueryView>
</Dialog>

<style>
  .detail-list {
    margin-top: 0;
  }
  .models-heading {
    margin-block: var(--space-section) var(--space-tight);
    font-size: var(--text-body-sm);
    font-weight: 600;
  }
  .revision-models li {
    display: grid;
    gap: 0.3rem;
    padding-block: 0.75rem;
    border-top: 1px solid var(--border-hairline);
  }
  .revision-model-name,
  .revision-capabilities {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-tight);
  }
  .revision-capabilities .badge {
    white-space: normal;
  }
  code {
    font-size: var(--text-caption);
  }
</style>
