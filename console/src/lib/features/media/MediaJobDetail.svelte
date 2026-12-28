<script lang="ts">
  import { errorClassLabel, formatDate, stateTitle } from '#lib/format.js';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import EntityLink from '#lib/components/EntityLink.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { apiKeyLookup } from '#lib/domain/entityLookup.svelte.js';
  import MediaTimeline from './MediaTimeline.svelte';
  import { mediaJobTone } from './mediaJobListState.js';
  import type { MediaJob, MediaContentVariant } from './api.js';

  let {
    job,
    canOperate,
    actionBusy,
    actionError,
    downloadVariant = $bindable(),
    onDownload,
    onRefresh,
    onRemove
  }: {
    job: MediaJob;
    canOperate: boolean;
    actionBusy: string | null;
    actionError: string | null;
    downloadVariant: MediaContentVariant;
    onDownload: () => void;
    onRefresh: () => void;
    onRemove: () => void;
  } = $props();

  const apiKeys = apiKeyLookup(() => Boolean(job.api_key_id));
  const apiKeyName = $derived(apiKeys.name(job.api_key_id));

  const variantLabels: Record<MediaContentVariant, string> = {
    video: 'Video',
    thumbnail: 'Thumbnail',
    spritesheet: 'Spritesheet'
  };

  const surfaceLabels: Readonly<Record<string, string>> = {
    openai: 'OpenAI',
    anthropic: 'Anthropic',
    gemini: 'Gemini',
    bedrock: 'Bedrock',
    native: 'Native'
  };
</script>

{#snippet fact(term: string, value: string)}
  <dt>{term}</dt>
  <dd>{value}</dd>
{/snippet}

<section class="card job-detail stack" aria-labelledby="job-state-heading">
  <div class="job-heading">
    <div>
      <h2 id="job-state-heading">{job.route}</h2>
      <p class="muted">{stateTitle(job.operation)}</p>
    </div>
    <StatusBadge label={stateTitle(job.state)} tone={mediaJobTone(job.state)} />
  </div>
  <dl class="detail-list">
    {@render fact('Lifecycle', stateTitle(job.lifecycle))}
    {@render fact('Progress', job.progress_percent == null ? '—' : `${job.progress_percent}%`)}
    <dt>Provider</dt>
    <dd>
      <EntityLink
        kind="provider"
        id={job.provider_id}
        label={job.provider_name || job.provider_id}
        mono={!job.provider_name}
      /><small>{job.provider_model}</small>
    </dd>
    {@render fact('Client surface', surfaceLabels[job.surface] ?? job.surface)}
    {@render fact(
      'Content status',
      job.content_available ? 'Available through the authenticated vendor API' : 'Not available'
    )}
    {@render fact('Created', formatDate(job.created_at))}
    {@render fact('Completed', job.completed_at ? formatDate(job.completed_at) : 'Not finished')}
    {@render fact('Last polled', job.last_polled_at ? formatDate(job.last_polled_at) : 'Never polled')}
    {@render fact('Expires', job.expires_at ? formatDate(job.expires_at) : 'No retention deadline')}
    {@render fact('Deleted', job.deleted_at ? formatDate(job.deleted_at) : 'Not deleted')}
    {@render fact('Updated', formatDate(job.updated_at))}
  </dl>
  <MediaTimeline {job} />
  {#if job.error_class || job.reconciliation_error}<Callout
      tone="danger"
      title={job.error_class ? errorClassLabel(job.error_class) : 'Status sync error'}
    >
      {job.reconciliation_error ?? 'The upstream job failed.'}
    </Callout>{/if}
  <dl class="detail-list">
    <dt>Gateway job ID</dt>
    <dd><code>{job.id}</code></dd>
    <dt>Upstream job</dt>
    <dd><code>{job.upstream_job_id ?? 'not assigned'}</code></dd>
    <dt>API key</dt>
    <dd>
      <EntityLink
        kind="api_key"
        id={job.api_key_id}
        label={apiKeyName ?? job.api_key_id}
        mono={!apiKeyName}
        copy
        copyAriaLabel={`Copy API key ID ${job.api_key_id}`}
      />
    </dd>
    <dt>Provider</dt>
    <dd>
      <EntityLink
        kind="provider"
        id={job.provider_id}
        label={job.provider_name || job.provider_id}
        mono={!job.provider_name}
        copy
        copyAriaLabel={`Copy provider ID ${job.provider_id}`}
      />
    </dd>
  </dl>
  {#if canOperate}
    <div class="form-actions job-actions">
      <Button
        onclick={onRefresh}
        busy={actionBusy === 'refresh'}
        disabled={actionBusy !== null && actionBusy !== 'refresh'}
      >
        {actionBusy === 'refresh' ? 'Refreshing…' : 'Refresh now'}
      </Button>
      {#if job.content_available && job.state === 'succeeded'}
        <SelectField label="Variant" options={variantLabels} bind:value={downloadVariant} />
        <Button
          onclick={onDownload}
          busy={actionBusy === 'download'}
          disabled={actionBusy !== null && actionBusy !== 'download'}
        >
          {actionBusy === 'download' ? 'Downloading…' : 'Download content'}
        </Button>
      {/if}
      {#if job.lifecycle !== 'deleted'}
        <Button
          variant="danger"
          onclick={onRemove}
          busy={actionBusy === 'delete'}
          disabled={actionBusy !== null && actionBusy !== 'delete'}
        >
          {actionBusy === 'delete' ? 'Deleting…' : 'Delete content'}
        </Button>
      {/if}
    </div>
  {/if}
  <FormErrorSummary message={actionError ?? undefined} />
</section>

<style>
  .job-detail {
    max-width: 64rem;
    padding: var(--pad-card);
  }
  .job-heading {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: var(--space);
  }
  .detail-list {
    margin-top: 0;
  }
  dd small {
    display: block;
    color: var(--foreground-muted);
  }
  .job-actions {
    align-items: flex-end;
  }
</style>
