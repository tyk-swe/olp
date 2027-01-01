<script lang="ts">
  import { resolve } from '$app/paths';
  import { createMutation, createQuery, useQueryClient } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import ConfirmDialog from '#lib/components/ConfirmDialog.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import EntityLink from '#lib/components/EntityLink.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import KeyValueField from '#lib/components/KeyValueField.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import { apiKeyKeys, getApiKey } from '#lib/domain/api-keys/api.js';
  import { requestKeys } from '#lib/domain/requests/api.js';
  import { useRouteLookup } from '#lib/domain/routes/lookup.svelte.js';
  import { formatCost, formatDate, formatInteger, stateTitle, statusLabel, statusTone } from '#lib/format.js';
  import {
    deleteFeedback,
    updateFeedback,
    type RequestDetail,
    type RequestFeedbackEntry,
    type UpdateFeedbackRequest
  } from '#lib/features/usage/history/api.js';
  import { buildFeedbackMetadata, splitFeedbackMetadata } from '#lib/features/usage/history/feedbackMetadata.js';
  import { errorMessage } from '#lib/management/http.js';
  import { useRole } from '#lib/session/useRole.svelte.js';

  let { data }: { data: RequestDetail } = $props();

  const role = useRole();
  const queryClient = useQueryClient();
  const routeLookup = useRouteLookup(() => data.route);
  const keyLookup = createQuery(() => {
    const keyId = data.api_key_id?.trim() ?? '';
    return {
      queryKey: apiKeyKeys.detail(keyId),
      queryFn: ({ signal }) => getApiKey(keyId, signal),
      enabled: Boolean(keyId) && role.allows('GET /api/v1/api-keys/{api_key_id}')
    };
  });

  const resolvedRoute = $derived(routeLookup.data ?? null);
  const resolvedKey = $derived(keyLookup.data ?? null);
  const canEditFeedback = $derived(role.allows('PATCH /api/v1/feedback/{feedback_id}'));
  const canDeleteFeedback = $derived(role.allows('DELETE /api/v1/feedback/{feedback_id}'));

  let editingId = $state<string | null>(null);
  let editScore = $state('');
  let editWeight = $state('');
  let editComment = $state('');
  let editTagsJson = $state('');
  // What the form was opened with. Only fields changed from it are sent, so a
  // save does not revert another reviewer's edit to the rest.
  let editOriginal = { value: 0, weight: 0, comment: '', tagsJson: '' };
  let feedbackActionError = $state('');
  let deletingEntry = $state<RequestFeedbackEntry | null>(null);

  // Derived so that a refetch of the same request does not discard an open edit.
  const requestId = $derived(data.id);

  $effect(() => {
    void requestId;
    editingId = null;
    deletingEntry = null;
    feedbackActionError = '';
  });

  async function refreshFeedbackQueries() {
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: requestKeys.detail(data.id) }),
      queryClient.invalidateQueries({ queryKey: ['requests', 'page'] })
    ]);
  }

  const updateMutation = createMutation(() => ({
    mutationFn: ({ id, body }: { id: string; body: UpdateFeedbackRequest }) => updateFeedback(id, body),
    onSuccess: async (_result, { id }) => {
      feedbackActionError = '';
      if (editingId === id) editingId = null;
      await refreshFeedbackQueries();
    },
    onError: (err) => {
      feedbackActionError = errorMessage(err, 'Feedback could not be updated.');
    }
  }));

  const deleteMutation = createMutation(() => ({
    mutationFn: (id: string) => deleteFeedback(id),
    onSuccess: async (_result, deletedId) => {
      feedbackActionError = '';
      if (editingId === deletedId) editingId = null;
      await refreshFeedbackQueries();
    },
    onError: (err) => {
      feedbackActionError = errorMessage(err, 'Feedback could not be deleted.');
    }
  }));

  function formatFeedbackValue(value: number): string {
    return value > 0 ? `+${value}` : `${value}`;
  }

  function startEdit(entry: RequestFeedbackEntry) {
    if (deleteMutation.isPending) return;
    const { comment, tagsJson } = splitFeedbackMetadata(entry.metadata);
    editingId = entry.id;
    editScore = String(entry.value);
    editWeight = String(entry.weight);
    editComment = comment;
    editTagsJson = tagsJson;
    editOriginal = { value: entry.value, weight: entry.weight, comment, tagsJson };
    feedbackActionError = '';
  }

  function cancelEdit() {
    editingId = null;
    feedbackActionError = '';
  }

  function submitEdit(event: SubmitEvent, entry: RequestFeedbackEntry) {
    event.preventDefault();
    if (updateMutation.isPending) return;
    const value = Number(editScore.trim());
    const weight = Number(editWeight.trim());
    if (!editScore.trim() || !Number.isFinite(value) || value < -10 || value > 10) {
      feedbackActionError = 'Score must be a number from -10 to 10.';
      return;
    }
    if (!editWeight.trim() || !Number.isFinite(weight) || weight < 0 || weight > 1) {
      feedbackActionError = 'Weight must be a number from 0 to 1.';
      return;
    }
    const body: UpdateFeedbackRequest = {};
    if (value !== editOriginal.value) body.value = value;
    if (weight !== editOriginal.weight) body.weight = weight;
    if (editComment.trim() !== editOriginal.comment || editTagsJson !== editOriginal.tagsJson) {
      const built = buildFeedbackMetadata(editComment, editTagsJson);
      if (!built.ok) {
        feedbackActionError = built.error;
        return;
      }
      body.metadata = built.metadata ?? {};
    }
    if (Object.keys(body).length === 0) {
      cancelEdit();
      return;
    }
    feedbackActionError = '';
    updateMutation.mutate({ id: entry.id, body });
  }
</script>

<section class="metric-grid" aria-label="Request summary">
  <article class="card metric-card">
    <p>Status</p>
    <strong>
      <StatusBadge
        tone={statusTone(data.status_code, data.error_class)}
        label={statusLabel(data.status_code, data.error_class)}
      />
    </strong>
  </article>
  <article class="card metric-card">
    <p>Total latency</p>
    <strong>
      {data.total_latency_ms == null ? '—' : `${data.total_latency_ms} ms`}
    </strong>
  </article>
  <article class="card metric-card">
    <p>First byte</p>
    <strong>
      {data.first_byte_ms == null ? '—' : `${data.first_byte_ms} ms`}
    </strong>
  </article>
  <article class="card metric-card">
    <p>Estimated cost</p>
    <strong class:unpriced={data.unpriced}>
      {formatCost(data.estimated_cost, data.currency)}
    </strong>
    {#if data.charge != null}<small>
        Charge {formatCost(data.charge, data.currency)}
      </small>{/if}
    {#if data.unpriced}<small class="unpriced"> Unpriced. No published price covered part of this request. </small>{/if}
    {#if data.estimated_cost != null}<details>
        <summary>Exact amount</summary>
        <p>{data.estimated_cost} {data.currency ?? ''}</p>
      </details>{/if}
  </article>
  {#if (data.feedback_count ?? 0) > 0 && data.feedback_score != null}
    <article class="card metric-card">
      <p>Feedback</p>
      <strong>
        {data.feedback_score > 0 ? `+${data.feedback_score.toFixed(2)}` : data.feedback_score.toFixed(2)}
      </strong>
      <small>{data.feedback_count} {data.feedback_count === 1 ? 'signal' : 'signals'}</small>
    </article>
  {/if}
  {#if data.attribution?.session}
    <article class="card metric-card">
      <p>Session</p>

      <strong>
        <a href={resolve(`requests?session_id=${encodeURIComponent(data.attribution.session)}`)} class="mono">
          {data.attribution.session}
        </a>
      </strong>

      <span>Requests in this session</span>
    </article>
  {/if}
</section>

<section class="card request-facts" aria-labelledby="decision-title">
  <h2 id="decision-title">Route decision</h2>
  <dl class="fact-grid fact-grid-4">
    <div>
      <dt>Request ID</dt>
      <dd class="mono">{data.id}</dd>
    </div>
    {#if data.trace_id}
      <div>
        <dt>Trace ID</dt>
        <dd class="mono">
          <a href={resolve(`traces/${encodeURIComponent(data.trace_id)}`)}>
            {data.trace_id}
          </a>
          <small class="id-meta">
            <CopyButton value={data.trace_id} label="Copy ID" context={`trace ${data.trace_id}`} />
            {#if data.trace_url}
              <a href={data.trace_url} target="_blank" rel="noreferrer">External trace</a>
            {/if}
          </small>
        </dd>
      </div>
    {/if}
    <div>
      <dt>Route</dt>
      <dd>
        {#if resolvedRoute}
          <a href={resolve(`routes/${resolvedRoute.id}`)}>{resolvedRoute.slug}</a>
          <small class="id-meta">
            <span class="mono">{resolvedRoute.id}</span>
            <CopyButton value={resolvedRoute.id} label="Copy ID" context={`route ${resolvedRoute.id}`} />
          </small>
        {:else}
          {data.route}
        {/if}
      </dd>
    </div>
    <div>
      <dt>Operation</dt>
      <dd>{stateTitle(data.operation)}</dd>
    </div>
    <div>
      <dt>Client surface</dt>
      <dd>{data.surface}</dd>
    </div>
    <div>
      <dt>Config snapshot</dt>
      <dd class="mono">{data.runtime_generation_id}</dd>
    </div>
    <div>
      <dt>API key</dt>
      <dd>
        {#if resolvedKey}
          <a href={resolve(`keys/${resolvedKey.id}`)}>{resolvedKey.name}</a>
          <small class="id-meta">
            <span class="mono">{resolvedKey.id}</span>
            <CopyButton value={resolvedKey.id} label="Copy ID" context={`API key ${resolvedKey.id}`} />
          </small>
        {:else if data.api_key_id}
          <span class="id-meta">
            <span class="mono">{data.api_key_id}</span>
            <CopyButton value={data.api_key_id} label="Copy ID" context={`API key ${data.api_key_id}`} />
          </span>
        {:else}
          —
        {/if}
      </dd>
    </div>
    <div>
      <dt>Input tokens</dt>
      <dd>{formatInteger(data.input_tokens)}</dd>
    </div>
    <div>
      <dt>Cached input tokens</dt>
      <dd>{formatInteger(data.cached_input_tokens)}</dd>
    </div>
    <div>
      <dt>Cache write tokens</dt>
      <dd>
        {formatInteger(data.cache_write_input_tokens)}
        {#if data.cache_write_5m_input_tokens || data.cache_write_1h_input_tokens}
          <small>
            5m {formatInteger(data.cache_write_5m_input_tokens)} · 1h {formatInteger(data.cache_write_1h_input_tokens)}
          </small>
        {/if}
      </dd>
    </div>
    <div>
      <dt>Output tokens</dt>
      <dd>{formatInteger(data.output_tokens)}</dd>
    </div>
    <div>
      <dt>Capture</dt>
      <dd>
        {#if data.local_payload_available}
          <StatusBadge
            tone="success"
            label="Locally retained"
            title="A redacted payload copy is retained locally in PostgreSQL"
          />
          <small>
            Redacted copy available{data.local_payload_expires_at
              ? ` until ${formatDate(data.local_payload_expires_at)}`
              : ''}.
          </small>
        {:else if data.local_payload_expires_at}
          <StatusBadge
            tone="warning"
            label="Local retention expired"
            title="The locally retained redacted payload has expired and is no longer readable"
          />
          <small>Expired {formatDate(data.local_payload_expires_at)}.</small>
        {:else if data.payload_captured}
          <StatusBadge label="Capture queued" title="Queued for capture, so delivery is not guaranteed" />
          <small>Queued for external sink; check audit log for delivery.</small>
        {:else}
          Not captured
        {/if}
      </dd>
    </div>
    <div>
      <dt>Usage completeness</dt>
      <dd>
        <StatusBadge
          tone={data.usage_complete === true ? 'success' : data.usage_complete === false ? 'warning' : 'neutral'}
          label={data.usage_complete == null ? 'Unknown' : data.usage_complete ? 'Complete' : 'Incomplete'}
        />
      </dd>
    </div>
    {#if data.attribution?.session}
      <div>
        <dt>Session</dt>
        <dd>
          <a href={resolve(`requests?session_id=${encodeURIComponent(data.attribution.session)}`)} class="mono">
            {data.attribution.session}
          </a>
        </dd>
      </div>
    {/if}
    <div>
      <dt>Started</dt>
      <dd>{formatDate(data.started_at)}</dd>
    </div>
    <div>
      <dt>Completed</dt>
      <dd>
        {data.completed_at ? formatDate(data.completed_at) : 'Still in flight'}
      </dd>
    </div>
  </dl>
  {#if data.guardrail_decisions?.length}
    <div class="policy-decisions">
      <h3>Guardrail decisions</h3>
      <ul>
        {#each data.guardrail_decisions as decision (`${decision.guardrail_id}-${decision.revision}-${decision.phase}-${decision.outcome}`)}
          <li>
            <EntityLink
              kind="guardrail"
              id={decision.guardrail_id}
              mono
              copy
              copyAriaLabel={`Copy guardrail ID ${decision.guardrail_id}`}
            /> · {stateTitle(decision.phase)} ·
            {stateTitle(decision.action)} · {stateTitle(decision.outcome)} ·
            {decision.latency_ms} ms
            {#if decision.categories?.length}<small>
                {decision.categories.join(', ')}
              </small>{/if}
          </li>
        {/each}
      </ul>
    </div>
  {/if}
  {#if data.feedback?.length}
    <div class="policy-decisions">
      <h3>Feedback</h3>
      {#if feedbackActionError}
        <p class="feedback-error" role="alert">{feedbackActionError}</p>
      {/if}
      <ul class="feedback-list">
        {#each data.feedback as entry (entry.id)}
          {@const meta = splitFeedbackMetadata(entry.metadata)}
          <li class="feedback-row">
            <div class="feedback-row-header">
              <div class="feedback-row-summary">
                <StatusBadge
                  tone={entry.value > 0 ? 'success' : entry.value < 0 ? 'danger' : 'neutral'}
                  label={formatFeedbackValue(entry.value)}
                />
                <span>· weight {entry.weight} · {entry.source} · {formatDate(entry.created_at)}</span>
              </div>
              {#if (canEditFeedback || canDeleteFeedback) && editingId !== entry.id}
                <div class="feedback-row-actions">
                  {#if canEditFeedback}
                    <Button
                      small
                      variant="quiet"
                      aria-label={`Edit feedback ${formatFeedbackValue(entry.value)}`}
                      onclick={() => startEdit(entry)}
                    >
                      Edit
                    </Button>
                  {/if}
                  {#if canDeleteFeedback}
                    <Button
                      small
                      variant="quiet"
                      aria-label={`Delete feedback ${formatFeedbackValue(entry.value)}`}
                      busy={deleteMutation.isPending && deleteMutation.variables === entry.id}
                      disabled={updateMutation.isPending}
                      onclick={() => {
                        feedbackActionError = '';
                        deletingEntry = entry;
                      }}
                    >
                      Delete
                    </Button>
                  {/if}
                </div>
              {/if}
            </div>
            {#if editingId === entry.id}
              <form
                class="feedback-edit-form"
                onsubmit={(event) => submitEdit(event, entry)}
                aria-label="Edit feedback entry"
              >
                <div class="feedback-edit-fields">
                  <InputField
                    label="Score (-10 to 10)"
                    name="edit_feedback_value"
                    class="mono"
                    inputmode="decimal"
                    bind:value={editScore}
                  />
                  <InputField
                    label="Weight (0 to 1)"
                    name="edit_feedback_weight"
                    class="mono"
                    inputmode="decimal"
                    bind:value={editWeight}
                  />
                </div>
                <TextareaField
                  label="Comment (optional)"
                  name="edit_feedback_comment"
                  rows={2}
                  placeholder="Explain what worked or failed..."
                  bind:value={editComment}
                />
                <KeyValueField
                  label="Tags (optional)"
                  keyPlaceholder="category"
                  valuePlaceholder="hallucination"
                  showJson={false}
                  bind:value={editTagsJson}
                />
                <div class="feedback-edit-actions">
                  <Button
                    small
                    type="submit"
                    srContext={`feedback ${formatFeedbackValue(entry.value)}`}
                    busy={updateMutation.isPending}
                  >
                    Save changes
                  </Button>
                  <Button
                    small
                    srContext={`editing feedback ${formatFeedbackValue(entry.value)}`}
                    onclick={cancelEdit}
                    disabled={updateMutation.isPending}
                  >
                    Cancel
                  </Button>
                </div>
              </form>
            {:else}
              {#if meta.comment}
                <p class="feedback-comment">{meta.comment}</p>
              {/if}
              {#if meta.tags.length > 0}
                <ul class="feedback-tags" aria-label="Feedback tags">
                  {#each meta.tags as tag (tag.key)}
                    <li class="feedback-tag mono">{tag.key}: {tag.value}</li>
                  {/each}
                </ul>
              {/if}
            {/if}
          </li>
        {/each}
      </ul>
    </div>
  {/if}
</section>

{#if deletingEntry}
  {@const entryToDelete = deletingEntry}
  <ConfirmDialog
    title="Delete feedback?"
    body={`Permanently remove the ${formatFeedbackValue(entryToDelete.value)} feedback entry from ${entryToDelete.source}.`}
    confirmLabel="Delete feedback"
    danger
    disabled={deleteMutation.isPending}
    onSettle={(confirmed) => {
      if (confirmed) deleteMutation.mutate(entryToDelete.id);
    }}
    onClose={() => {
      deletingEntry = null;
    }}
  />
{/if}

<style>
  small.unpriced {
    display: block;
    margin-top: 0.3rem;
    font-size: var(--text-caption);
  }
  .metric-card a {
    overflow-wrap: anywhere;
  }
  .request-facts {
    margin-top: var(--space);
    padding: var(--pad-card);
  }
  .policy-decisions {
    margin-top: var(--pad-card);
    padding-top: var(--space);
    border-top: 1px solid var(--border-hairline);
  }
  .policy-decisions li {
    margin-top: var(--space-tight);
    overflow-wrap: anywhere;
  }
  .policy-decisions small {
    display: block;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  dd a {
    text-decoration: underline;
    text-underline-offset: 0.15em;
  }
  dd small {
    display: block;
    color: var(--foreground-muted);
  }
  .id-meta {
    display: inline-flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-tight);
    margin-top: 0.2rem;
    font-size: var(--text-caption);
  }
  .id-meta a {
    display: inline-flex;
    align-items: center;
    min-width: var(--target-min);
    min-height: var(--target-min);
  }
  .feedback-error {
    margin: var(--space-tight) 0 0;
    color: var(--danger);
    font-size: var(--text-caption);
  }
  .feedback-list {
    list-style: none;
    padding: 0;
    margin: var(--space-tight) 0 0;
    display: grid;
    gap: var(--space-tight);
  }
  .feedback-row {
    margin-top: 0;
    padding: 0.5rem 0.625rem;
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-card);
  }
  .feedback-row-header {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-tight);
  }
  .feedback-row-summary {
    display: inline-flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.375rem;
  }
  .feedback-row-actions {
    display: inline-flex;
    align-items: center;
    gap: 0.25rem;
  }
  .feedback-comment {
    margin: 0.375rem 0 0;
    white-space: pre-wrap;
    font-size: var(--text-body-sm);
  }
  .feedback-tags {
    list-style: none;
    padding: 0;
    margin: 0.375rem 0 0;
    display: flex;
    flex-wrap: wrap;
    gap: 0.375rem;
  }
  .feedback-tag {
    margin-top: 0;
    padding: 0.125rem 0.45rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-pill);
    background: var(--surface-subtle);
    font-size: var(--text-caption);
    color: var(--foreground-muted);
  }
  .feedback-edit-form {
    display: grid;
    gap: 0.5rem;
    margin-top: 0.5rem;
    padding-top: 0.5rem;
    border-top: 1px solid var(--border-hairline);
  }
  .feedback-edit-fields {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(9rem, 1fr));
    gap: 0.5rem;
  }
  .feedback-edit-actions {
    display: flex;
    gap: 0.375rem;
  }
</style>
