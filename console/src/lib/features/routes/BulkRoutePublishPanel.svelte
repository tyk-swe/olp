<script lang="ts">
  import QueryTable from '#lib/components/QueryTable.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import type { BatchRouteConflictPolicy } from './api.js';
  import {
    CONFLICT_POLICY_LABELS,
    SLUG_FORMAT_OPTIONS,
    type BulkPublishCandidate,
    type SlugFormat
  } from './bulkPublish.js';

  let {
    candidates,
    slugs,
    slugFormat,
    conflictPolicy = $bindable<BatchRouteConflictPolicy>('skip_existing'),
    errors,
    busy = false,
    heading = 'Bulk route publication',
    showProvider = false,
    onFormatChange,
    onSlugChange
  }: {
    candidates: readonly BulkPublishCandidate[];
    slugs: Record<string, string>;
    slugFormat: SlugFormat;
    conflictPolicy: BatchRouteConflictPolicy;
    errors: Record<string, string>;
    busy?: boolean;
    heading?: string;
    showProvider?: boolean;
    onFormatChange: (format: SlugFormat) => void;
    onSlugChange: (id: string, value: string) => void;
  } = $props();

  const groupId = $props.id();
</script>

<div class="bulk-panel stack">
  {#if heading}
    <h2>{heading}</h2>
  {/if}

  <div class="bulk-controls">
    <SegmentedRadioGroup
      label="Slug format"
      name="{groupId}-slug-format"
      value={slugFormat}
      items={SLUG_FORMAT_OPTIONS}
      onChange={(next) => onFormatChange(next as SlugFormat)}
    />
    <div class="conflict-select">
      <SelectField
        label="If slug exists"
        bind:value={conflictPolicy}
        options={CONFLICT_POLICY_LABELS}
        disabled={busy}
      />
    </div>
  </div>

  <div class="preview-table-wrap">
    <QueryTable
      label="Bulk route slug assignments"
      emptyText="Select eligible models to assign route slugs."
      rows={candidates}
      key={(candidate) => candidate.id}
      tableClass="preview-table"
      columns={[
        { label: 'Model', class: 'col-model' },
        { label: 'Route slug', class: 'col-slug' }
      ]}
    >
      {#snippet row(candidate)}
        {@const error = errors[candidate.id]}
        <td class="model-cell">
          <code>{candidate.upstreamModel}</code>
          {#if showProvider}
            <small class="muted provider-sub">{candidate.providerName}</small>
          {/if}
        </td>
        <td class="slug-cell">
          <input
            type="text"
            class="slug-input"
            aria-label={`Route slug for ${candidate.upstreamModel}`}
            aria-invalid={error ? 'true' : undefined}
            aria-describedby={error ? `${groupId}-err-${candidate.id}` : undefined}
            value={slugs[candidate.id] ?? ''}
            disabled={busy}
            oninput={(event) => onSlugChange(candidate.id, event.currentTarget.value)}
          />
          {#if error}
            <small id={`${groupId}-err-${candidate.id}`} class="slug-error" role="alert">{error}</small>
          {/if}
        </td>
      {/snippet}
    </QueryTable>
  </div>

  <p class="publish-note muted">
    Publishes {candidates.length}
    {candidates.length === 1 ? 'route' : 'routes'} in 1 atomic runtime generation.
  </p>
</div>

<style>
  .bulk-panel {
    min-width: 0;
  }

  .bulk-controls {
    display: flex;
    flex-wrap: wrap;
    align-items: flex-end;
    justify-content: space-between;
    gap: 0.75rem 1rem;
  }

  .conflict-select {
    min-width: 11rem;
  }

  .preview-table-wrap {
    max-height: 45vh;
    overflow: auto;
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
    background: var(--surface);
    scroll-padding-top: var(--scroll-padding-sticky-table-header);
  }

  .preview-table-wrap :global(.scroll-table) {
    margin-top: 0;
  }

  .preview-table-wrap :global(.preview-table) {
    width: 100%;
    border-collapse: collapse;
    text-align: left;
  }

  .preview-table-wrap :global(.preview-table thead th) {
    position: sticky;
    top: 0;
    z-index: 1;
    padding: 0.5rem 0.75rem;
    border-bottom: 1px solid var(--border);
    background: var(--surface-subtle);
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    font-weight: 500;
  }

  .preview-table-wrap :global(.col-model) {
    width: 42%;
  }

  .preview-table-wrap :global(.col-slug) {
    width: 58%;
  }

  .preview-table-wrap :global(.preview-table tbody tr + tr) {
    border-top: 1px solid var(--border-hairline);
  }

  .model-cell {
    padding: 0.5rem 0.75rem;
    vertical-align: middle;
    overflow-wrap: anywhere;
  }

  .model-cell code {
    color: var(--foreground-muted);
    font-family: var(--font-mono);
    font-size: var(--text-caption);
  }

  .provider-sub {
    display: block;
    margin-top: 0.125rem;
    font-size: var(--text-caption);
  }

  .slug-cell {
    padding: 0.375rem 0.75rem;
    vertical-align: middle;
  }

  .slug-input {
    width: 100%;
    min-height: var(--control-height-sm);
    padding: 0.25rem 0.625rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--field);
    color: var(--foreground);
    font-family: var(--font-mono);
    font-size: var(--text-caption);
  }

  .slug-input:focus-visible {
    border-color: var(--focus);
    outline: 2px solid var(--focus);
    outline-offset: -1px;
  }

  .slug-input[aria-invalid='true'] {
    border-color: var(--danger);
  }

  .slug-error {
    display: block;
    margin-top: 0.25rem;
    color: var(--danger);
    font-size: var(--text-caption);
  }

  .publish-note {
    margin: 0;
    font-size: var(--text-body-sm);
  }
</style>
