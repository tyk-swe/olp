<script lang="ts">
  import { resolve } from '$app/paths';
  import { createMutation, useQueryClient } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import { requestKeys } from '#lib/domain/requests/api.js';
  import { useRouteLookup } from '#lib/domain/routes/lookup.svelte.js';
  import SaveToDatasetDialog from '#lib/features/agents/publications/SaveToDatasetDialog.svelte';
  import { buildPlaygroundReplayHref } from '#lib/features/playground/playgroundParams.js';
  import { errorMessage } from '#lib/management/http.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { createRequestFeedback, type RequestDetail } from './api.js';
  import RequestCodeExportDialog from './RequestCodeExportDialog.svelte';

  let { data }: { data: RequestDetail } = $props();

  const role = useRole();
  const queryClient = useQueryClient();
  let exportOpen = $state(false);
  let saveDatasetOpen = $state(false);

  let scoreFormOpen = $state(false);
  let customScore = $state('1');
  let customWeight = $state('1');
  let feedbackError = $state('');
  let feedbackNotice = $state('');

  $effect(() => {
    void data.id;
    exportOpen = false;
    saveDatasetOpen = false;
    scoreFormOpen = false;
    feedbackError = '';
    feedbackNotice = '';
  });

  const routeLookup = useRouteLookup(() => data.route);

  const feedbackMutation = createMutation(() => ({
    mutationFn: (payload: { value: number; weight: number }) =>
      createRequestFeedback(data.id, { value: payload.value, weight: payload.weight, source: 'console' }),
    onSuccess: async (entry) => {
      feedbackError = '';
      feedbackNotice = `Saved score ${entry.value > 0 ? `+${entry.value}` : entry.value}`;
      scoreFormOpen = false;
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: requestKeys.detail(data.id) }),
        queryClient.invalidateQueries({ queryKey: ['requests', 'page'] })
      ]);
    },
    onError: (err) => {
      feedbackNotice = '';
      feedbackError = errorMessage(err, 'Feedback could not be saved.');
    }
  }));

  const canOpenPlayground = $derived(role.allows('POST /api/v1/playground'));
  const canReadPayload = $derived(role.allows('GET /api/v1/requests/{request_id}/payload'));
  const canSubmitFeedback = $derived(role.allows('POST /api/v1/requests/{request_id}/feedback'));
  const canWriteDataset = $derived(role.allows('POST /api/v1/evals/datasets/{dataset_id}/items'));
  const canSaveToDataset = $derived(Boolean(data.local_payload_available) && canReadPayload && canWriteDataset);
  const resolvedRouteSlug = $derived(routeLookup.data?.slug?.trim() || data.route?.trim() || '');

  const playgroundHref = $derived(
    buildPlaygroundReplayHref(resolve('playground'), {
      route: resolvedRouteSlug,
      surface: data.surface,
      operation: data.operation,
      replayRequestId: data.local_payload_available && canReadPayload ? data.id : undefined
    })
  );

  function submitQuickFeedback(value: number) {
    if (feedbackMutation.isPending) return;
    feedbackError = '';
    feedbackNotice = '';
    feedbackMutation.mutate({ value, weight: 1 });
  }

  function submitWeightedFeedback(event: SubmitEvent) {
    event.preventDefault();
    if (feedbackMutation.isPending) return;
    const score = Number(customScore.trim());
    const weight = Number(customWeight.trim());
    if (!Number.isFinite(score) || score < -10 || score > 10) {
      feedbackError = 'Score must be a number from -10 to 10.';
      return;
    }
    if (!Number.isFinite(weight) || weight < 0 || weight > 1) {
      feedbackError = 'Weight must be a number from 0 to 1.';
      return;
    }
    feedbackError = '';
    feedbackNotice = '';
    feedbackMutation.mutate({ value: score, weight });
  }
</script>

{#if canSubmitFeedback}
  <div class="feedback-controls" role="group" aria-label="Request feedback">
    <Button
      small
      onclick={() => submitQuickFeedback(1)}
      busy={feedbackMutation.isPending}
      aria-label="+1 Thumbs up"
      title="Record positive feedback (+1)"
    >
      +1
    </Button>
    <Button
      small
      onclick={() => submitQuickFeedback(-1)}
      busy={feedbackMutation.isPending}
      aria-label="-1 Thumbs down"
      title="Record negative feedback (-1)"
    >
      -1
    </Button>
    <Button
      small
      onclick={() => {
        scoreFormOpen = !scoreFormOpen;
        feedbackError = '';
      }}
      aria-expanded={scoreFormOpen}
    >
      Score
    </Button>
  </div>
{/if}

{#if canOpenPlayground}
  <a class="button button-secondary button-sm" href={playgroundHref}>
    <NavIcon name="playground" size={14} />
    Open in Playground
  </a>
{/if}

{#if canSaveToDataset}
  <Button small onclick={() => (saveDatasetOpen = true)}>Save to dataset</Button>
{/if}

<Button small onclick={() => (exportOpen = true)}>
  <NavIcon name="code" size={14} />
  Export code
</Button>

{#if scoreFormOpen && canSubmitFeedback}
  <form class="weighted-feedback-form card" onsubmit={submitWeightedFeedback} aria-label="Weighted feedback score">
    <div class="weighted-feedback-fields">
      <InputField
        label="Score (-10 to 10)"
        name="feedback_value"
        class="mono"
        inputmode="decimal"
        bind:value={customScore}
      />
      <InputField
        label="Weight (0 to 1)"
        name="feedback_weight"
        class="mono"
        inputmode="decimal"
        bind:value={customWeight}
      />
    </div>
    <div class="weighted-feedback-actions">
      <Button small type="submit" busy={feedbackMutation.isPending}>Save score</Button>
      <Button small onclick={() => (scoreFormOpen = false)}>Cancel</Button>
    </div>
  </form>
{/if}

{#if feedbackNotice}
  <span class="feedback-status muted" role="status">{feedbackNotice}</span>
{/if}
{#if feedbackError}
  <span class="feedback-error" role="alert">{feedbackError}</span>
{/if}

{#if exportOpen}
  <RequestCodeExportDialog
    {data}
    routeSlug={resolvedRouteSlug}
    playgroundHref={canOpenPlayground ? playgroundHref : null}
    onClose={() => (exportOpen = false)}
  />
{/if}

{#if saveDatasetOpen}
  <SaveToDatasetDialog
    projectId={routeLookup.data?.project_id ?? ''}
    requestId={data.id}
    metadata={{
      source: 'request_log',
      request_id: data.id,
      ...(data.trace_id ? { trace_id: data.trace_id } : {}),
      route: resolvedRouteSlug || data.route
    }}
    onClose={() => (saveDatasetOpen = false)}
  />
{/if}

<style>
  .feedback-controls {
    display: inline-flex;
    align-items: center;
    gap: 0.375rem;
  }
  .weighted-feedback-form {
    display: flex;
    flex-wrap: wrap;
    align-items: flex-end;
    gap: 0.5rem;
    padding: 0.625rem 0.75rem;
  }
  .weighted-feedback-fields {
    display: flex;
    gap: 0.5rem;
  }
  .weighted-feedback-actions {
    display: flex;
    gap: 0.375rem;
  }
  .feedback-status {
    font-size: var(--text-caption);
  }
  .feedback-error {
    color: var(--danger);
    font-size: var(--text-caption);
  }
</style>
