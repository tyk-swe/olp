<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import { ApiProblem, errorMessage } from '#lib/management/http.js';
  import { confirmProductionPromotion } from './promotionGuard.js';
  import {
    setPromptLabelSplit,
    type PromptLabelTarget,
    type Publication,
    type PublicationLabel,
    type RevisionSummary
  } from './publicationApi.js';

  let {
    publication,
    revisions,
    canManage,
    disabled = false,
    onUpdated
  }: {
    publication: Publication;
    revisions: readonly RevisionSummary[];
    canManage: boolean;
    disabled?: boolean;
    onUpdated: (updated: Publication) => void;
  } = $props();

  const maxTargets = 10;
  let activeLabel = $state<PublicationLabel>('production');
  let targets = $state<PromptLabelTarget[]>([]);
  let busyKey = $state('');
  let error = $state('');
  let incompatibleWarning = $state('');
  let allowIncompatible = $state(false);
  let targetsContainer = $state<HTMLDivElement | null>(null);

  const saving = $derived(busyKey !== '');
  const savedTargets = $derived(publication.labels?.[activeLabel] ?? []);
  const totalWeight = $derived(targets.reduce((sum, t) => sum + (Number.isFinite(t.weight) ? t.weight : 0), 0));
  const validTargets = $derived(
    targets.length > 0 &&
      targets.length <= maxTargets &&
      totalWeight === 100 &&
      targets.every((t) => t.revision_id && Number.isInteger(t.weight) && t.weight >= 1 && t.weight <= 100) &&
      new Set(targets.map((t) => t.revision_id)).size === targets.length
  );

  $effect(() => {
    const current = publication.labels?.[activeLabel];
    if (current && current.length > 0) {
      targets = current.map((t) => ({ revision_id: t.revision_id, weight: t.weight }));
    } else if (publication.revision_id) {
      targets = [{ revision_id: publication.revision_id, weight: 100 }];
    } else {
      targets = [];
    }
    error = '';
    resetAcknowledgement();
  });

  function revisionLabel(id: string): string {
    const idx = revisions.findIndex((r) => r.id === id);
    const short = id.slice(0, 8);
    if (idx === 0) return `Latest (${short})`;
    if (idx > 0) return `Rev -${idx} (${short})`;
    return short;
  }

  const revisionOptions = $derived(revisions.map((rev) => ({ value: rev.id, label: revisionLabel(rev.id) })));

  function resetAcknowledgement() {
    incompatibleWarning = '';
    allowIncompatible = false;
  }

  function addCandidate() {
    const used = new Set(targets.map((t) => t.revision_id));
    const next = revisions.find((r) => !used.has(r.id));
    if (!next) return;
    if (targets.length === 1 && targets[0].weight === 100) {
      targets = [
        { revision_id: targets[0].revision_id, weight: 90 },
        { revision_id: next.id, weight: 10 }
      ];
    } else {
      targets = [...targets, { revision_id: next.id, weight: 10 }];
    }
    resetAcknowledgement();
  }

  function removeTarget(index: number) {
    const next = targets.filter((_, i) => i !== index);
    if (next.length === 1) {
      next[0] = { ...next[0], weight: 100 };
    }
    targets = next;
    resetAcknowledgement();
    void focusAfterRemoval({
      index,
      container: targetsContainer,
      getItems: () => targetsContainer?.querySelectorAll<HTMLElement>('[data-split-remove]') ?? null
    });
  }

  function applyPreset(primaryWeight: number) {
    if (targets.length !== 2) return;
    targets = [
      { ...targets[0], weight: primaryWeight },
      { ...targets[1], weight: 100 - primaryWeight }
    ];
  }

  async function saveSplit(key: string, overrideTargets?: PromptLabelTarget[], noticeMsg?: string) {
    if (!canManage || saving || disabled) return;
    const payload = overrideTargets ?? targets;
    if (payload.reduce((s, t) => s + t.weight, 0) !== 100) {
      error = 'Weights must sum to 100%.';
      return;
    }
    busyKey = key;
    error = '';
    try {
      const updated = await setPromptLabelSplit(
        { id: publication.id, etag: publication.etag },
        activeLabel,
        payload,
        allowIncompatible,
        crypto.randomUUID()
      );
      resetAcknowledgement();
      onUpdated(updated);
      notify(noticeMsg ?? `Updated ${activeLabel} traffic split.`);
    } catch (cause) {
      const msg = errorMessage(cause, 'Failed to update traffic split.');
      if (
        cause instanceof ApiProblem &&
        cause.problem.status === 422 &&
        cause.problem.type === 'https://openllmproxy.dev/problems/incompatible_variable_schema'
      ) {
        incompatibleWarning = msg;
      } else {
        error = msg;
      }
    } finally {
      busyKey = '';
    }
  }

  async function promoteTo100(revisionId: string) {
    if (!canManage || saving || disabled) return;
    const confirmed = await confirmProductionPromotion({
      label: activeLabel,
      publicationName: publication.name,
      revisionId
    });
    if (!confirmed) return;
    await saveSplit(
      `promote:${revisionId}`,
      [{ revision_id: revisionId, weight: 100 }],
      `Promoted ${revisionId.slice(0, 8)} to 100% on ${activeLabel}.`
    );
  }

  const unusedRevisions = $derived(revisions.filter((r) => !targets.some((t) => t.revision_id === r.id)));
</script>

<div class="stack split-panel" data-testid="prompt-label-split-panel">
  <div class="split-head">
    <h3>Weighted label routing</h3>
    <div class="label-tabs" role="tablist" aria-label="Prompt label">
      <button
        type="button"
        role="tab"
        disabled={saving}
        class="tab-btn"
        class:active={activeLabel === 'production'}
        aria-selected={activeLabel === 'production'}
        onclick={() => (activeLabel = 'production')}
      >
        Production
        {#if (publication.labels?.production?.length ?? 0) > 1}
          <StatusBadge label="Split" />
        {/if}
      </button>
      <button
        type="button"
        role="tab"
        disabled={saving}
        class="tab-btn"
        class:active={activeLabel === 'staging'}
        aria-selected={activeLabel === 'staging'}
        onclick={() => (activeLabel = 'staging')}
      >
        Staging
        {#if (publication.labels?.staging?.length ?? 0) > 1}
          <StatusBadge label="Split" />
        {/if}
      </button>
    </div>
  </div>

  <p class="section-help">
    Assign up to {maxTargets} published revisions to <code>{activeLabel}</code> with integer weights totaling 100%. Requests
    with an affinity key stick to a single revision. Unpinned requests follow the configured split.
  </p>

  {#if revisions.length === 0}
    <p class="inline-status">Publish at least one revision before configuring weighted label routing.</p>
  {:else}
    <div class="targets-list" bind:this={targetsContainer}>
      {#each targets as target, idx (idx)}
        <div class="target-row" data-testid={`split-row-${idx}`}>
          <div class="target-select">
            <SelectField
              inline
              label={`Revision ${idx + 1}`}
              disabled={!canManage || saving || disabled}
              options={revisionOptions}
              onchange={resetAcknowledgement}
              bind:value={target.revision_id}
            />
          </div>
          <div class="weight-input">
            <input
              type="number"
              min="1"
              max="100"
              step="1"
              aria-label={`Weight percent for revision ${idx + 1}`}
              disabled={!canManage || saving || disabled}
              value={target.weight}
              oninput={(e) => {
                const parsed = e.currentTarget.valueAsNumber;
                targets = targets.map((t, i) => (i === idx ? { ...t, weight: Number.isNaN(parsed) ? 0 : parsed } : t));
              }}
            />
            <span>%</span>
          </div>
          <Button
            variant="quiet"
            srContext={`revision ${target.revision_id.slice(0, 8)}`}
            busy={busyKey === `promote:${target.revision_id}`}
            disabled={!canManage || saving || disabled}
            onclick={() => void promoteTo100(target.revision_id)}
          >
            Promote 100%
          </Button>
          {#if targets.length > 1}
            <Button
              variant="quiet"
              data-split-remove
              srContext={`revision ${target.revision_id.slice(0, 8)}`}
              busy={false}
              disabled={!canManage || saving || disabled}
              onclick={() => removeTarget(idx)}
            >
              Remove
            </Button>
          {/if}
        </div>
      {/each}
    </div>

    <div class="split-bar" aria-hidden="true">
      {#each targets as target, idx (idx)}
        {#if target.weight > 0}
          <div
            class="split-segment"
            class:secondary={idx % 2 === 1}
            style={`width: ${Math.min(100, Math.max(0, target.weight))}%`}
          >
            {target.weight}%
          </div>
        {/if}
      {/each}
    </div>

    <div class="split-summary">
      <StatusBadge tone={totalWeight === 100 ? 'success' : 'warning'} label={`Total: ${totalWeight}%`} />
      {#if targets.length === 2}
        <div class="presets">
          <Button
            variant="quiet"
            busy={false}
            disabled={!canManage || saving || disabled}
            onclick={() => applyPreset(90)}
          >
            90 / 10
          </Button>
          <Button
            variant="quiet"
            busy={false}
            disabled={!canManage || saving || disabled}
            onclick={() => applyPreset(50)}
          >
            50 / 50
          </Button>
        </div>
      {/if}
      {#if savedTargets.length > 0}
        <span class="section-help">
          Active: {savedTargets.map((t) => `${t.revision_id.slice(0, 8)} (${t.weight}%)`).join(' · ')}
        </span>
      {/if}
    </div>

    {#if incompatibleWarning}
      <Callout tone="warning" title="Incompatible variable schemas detected">
        <p>{incompatibleWarning}</p>
        <label class="ack-checkbox">
          <input type="checkbox" bind:checked={allowIncompatible} />
          <span>
            I acknowledge that candidate revisions require different variables and want to apply this split anyway.
          </span>
        </label>
      </Callout>
    {/if}

    {#if error}
      <Callout tone="danger">{error}</Callout>
    {/if}

    <div class="page-actions">
      <Button
        variant="primary"
        disabled={!canManage || saving || disabled || !validTargets || (!!incompatibleWarning && !allowIncompatible)}
        busy={busyKey === 'save'}
        onclick={() => void saveSplit('save')}
      >
        Save {activeLabel} split
      </Button>
      {#if unusedRevisions.length > 0 && targets.length < maxTargets}
        <Button variant="quiet" busy={false} disabled={!canManage || saving || disabled} onclick={addCandidate}>
          Add revision to split
        </Button>
      {/if}
    </div>
  {/if}
</div>

<style>
  .split-panel {
    border-top: 1px solid var(--border);
    padding-top: 1rem;
  }
  .split-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem;
    flex-wrap: wrap;
  }
  .label-tabs {
    display: inline-flex;
    gap: 0.25rem;
  }
  .tab-btn {
    display: inline-flex;
    align-items: center;
    gap: 0.4rem;
    padding: 0.35rem 0.75rem;
    border: 1px solid var(--border);
    border-radius: 0.375rem;
    background: transparent;
    cursor: pointer;
    font: inherit;
  }
  .tab-btn.active {
    background: var(--surface-subtle);
    border-color: var(--primary);
    font-weight: 600;
  }
  .targets-list {
    display: flex;
    flex-direction: column;
    gap: 0.5rem;
  }
  .target-row {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    flex-wrap: wrap;
  }
  .target-select {
    flex: 1 1 14rem;
    min-width: 12rem;
  }
  .weight-input {
    display: inline-flex;
    align-items: center;
    gap: 0.25rem;
  }
  .weight-input input {
    width: 4.5rem;
  }
  .split-bar {
    display: flex;
    height: 1.35rem;
    border-radius: 0.375rem;
    overflow: hidden;
    background: var(--surface-subtle);
    font-size: 0.75rem;
    font-weight: 600;
    color: var(--primary-foreground);
  }
  .split-segment {
    display: flex;
    align-items: center;
    justify-content: center;
    background: var(--primary);
    transition: width 120ms ease;
  }
  .split-segment.secondary {
    background: #0d9488;
    color: #fff;
  }
  .split-summary {
    display: flex;
    align-items: center;
    gap: 0.75rem;
    flex-wrap: wrap;
  }
  .presets {
    display: inline-flex;
    gap: 0.25rem;
  }
  .ack-checkbox {
    display: flex;
    align-items: flex-start;
    gap: 0.5rem;
    margin-top: 0.5rem;
  }
</style>
