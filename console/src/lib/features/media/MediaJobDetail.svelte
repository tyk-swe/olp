<script lang="ts">
  import { formatDate, stateTitle } from '#lib/format.js';
  import Callout from '#lib/components/Callout.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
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

<section class="card job-detail" aria-labelledby="job-state-heading">
  <div class="job-heading">
    <div>
      <h2 id="job-state-heading">{job.route}</h2>
      <p class="muted">{stateTitle(job.operation)}</p>
    </div>
    <StatusBadge label={stateTitle(job.state)} tone={mediaJobTone(job.state)} />
  </div>
  <dl class="detail-list">
    <dt>Lifecycle</dt>
    <dd>{stateTitle(job.lifecycle)}</dd>
    <dt>Progress</dt>
    <dd>
      {job.progress_percent == null ? '—' : `${job.progress_percent}%`}
    </dd>
    <dt>Provider</dt>
    <dd>
      {job.provider_name}<small>{job.provider_model}</small>
    </dd>
    <dt>Client surface</dt>
    <dd>{surfaceLabels[job.surface] ?? job.surface}</dd>
    <dt>Content status</dt>
    <dd>
      {job.content_available
        ? 'Available through the authenticated vendor API'
        : 'Not available'}
    </dd>
    <dt>Created</dt>
    <dd>{formatDate(job.created_at)}</dd>
    <dt>Completed</dt>
    <dd>
      {job.completed_at ? formatDate(job.completed_at) : 'Not finished'}
    </dd>
    <dt>Last polled</dt>
    <dd>
      {job.last_polled_at ? formatDate(job.last_polled_at) : 'Never polled'}
    </dd>
    <dt>Expires</dt>
    <dd>
      {job.expires_at ? formatDate(job.expires_at) : 'No retention deadline'}
    </dd>
    <dt>Deleted</dt>
    <dd>
      {job.deleted_at ? formatDate(job.deleted_at) : 'Not deleted'}
    </dd>
    <dt>Updated</dt>
    <dd>{formatDate(job.updated_at)}</dd>
  </dl>
  <MediaTimeline {job} />
  {#if job.error_class || job.reconciliation_error}<Callout
      tone="danger"
      title={job.error_class
        ? stateTitle(job.error_class)
        : 'Reconciliation error'}
    >
      {job.reconciliation_error ?? 'The upstream job failed.'}
    </Callout>{/if}
  <dl class="detail-list">
    <dt>OLP job</dt>
    <dd><code>{job.id}</code></dd>
    <dt>Upstream job</dt>
    <dd><code>{job.upstream_job_id ?? 'not assigned'}</code></dd>
    <dt>API key ID</dt>
    <dd><code>{job.api_key_id}</code></dd>
    <dt>Provider ID</dt>
    <dd><code>{job.provider_id}</code></dd>
  </dl>
  {#if canOperate}
    <div class="form-actions job-actions">
      <button
        class="button button-secondary"
        type="button"
        onclick={onRefresh}
        disabled={actionBusy !== null}
      >
        {actionBusy === 'refresh' ? 'Refreshing…' : 'Refresh now'}
      </button>
      {#if job.content_available && job.state === 'succeeded'}
        <label class="form-field">
          Variant
          <select bind:value={downloadVariant}>
            {#each Object.entries(variantLabels) as [value, label] (value)}
              <option {value}>{label}</option>
            {/each}
          </select>
        </label>
        <button
          class="button button-secondary"
          type="button"
          onclick={onDownload}
          disabled={actionBusy !== null}
        >
          {actionBusy === 'download' ? 'Downloading…' : 'Download content'}
        </button>
      {/if}
      {#if job.lifecycle !== 'deleted'}
        <button
          class="button button-danger"
          type="button"
          onclick={onRemove}
          disabled={actionBusy !== null}
        >
          {actionBusy === 'delete' ? 'Deleting…' : 'Delete content'}
        </button>
      {/if}
    </div>
  {/if}
  {#if actionError}<div class="inline-problem" role="alert">
      {actionError}
    </div>{/if}
</section>

<style>
  .job-detail {
    display: grid;
    max-width: 64rem;
    gap: var(--space);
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
