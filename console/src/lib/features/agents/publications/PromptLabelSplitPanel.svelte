<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import { ApiProblem, errorMessage } from '#lib/management/http.js';
  import {
    setPromptLabelSplit,
    type PromptLabelTarget,
    type Publication,
    type PublicationLabel,
    type RevisionSummary
  } from './publicationApi.js';
  import { formatRevisionLabel } from './revisionFormat.js';

  type DraftSplitTarget = { revision_id: string; weightText: string };

  type ParsedWeight = { numericValue: number; validWeight: number | null; error?: string };

  type RowValidation = {
    revisionError?: string;
    weightError?: string;
    numericWeight: number;
    validWeight: number | null;
  };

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
  const panelId = $props.id();

  let activeLabel = $state<PublicationLabel>('production');
  let targets = $state<DraftSplitTarget[]>([]);
  let busyKey = $state('');
  let error = $state('');
  let incompatibleWarning = $state('');
  let allowIncompatible = $state(false);
  let targetsContainer = $state<HTMLDivElement | null>(null);

  function parseWeight(weightText: string): ParsedWeight {
    const trimmed = weightText.trim();
    if (!trimmed) {
      return { numericValue: 0, validWeight: null, error: 'Enter a whole number between 1 and 100.' };
    }
    const rawNumber = Number(trimmed);
    const numericValue = Number.isFinite(rawNumber) ? rawNumber : 0;
    if (!/^-?\d+$/.test(trimmed)) {
      return { numericValue, validWeight: null, error: 'Weight must be a whole number between 1 and 100.' };
    }
    if (!Number.isInteger(rawNumber) || rawNumber < 1 || rawNumber > 100) {
      return { numericValue, validWeight: null, error: 'Weight must be between 1 and 100.' };
    }
    return { numericValue: rawNumber, validWeight: rawNumber };
  }

  const saving = $derived(busyKey !== '');
  const savedTargets = $derived(publication.labels?.[activeLabel] ?? []);
  const labelItems = $derived([
    {
      value: 'production',
      label: (publication.labels?.production?.length ?? 0) > 1 ? 'Production (split)' : 'Production'
    },
    { value: 'staging', label: (publication.labels?.staging?.length ?? 0) > 1 ? 'Staging (split)' : 'Staging' }
  ]);

  const rowValidations = $derived.by<RowValidation[]>(() => {
    const counts: Record<string, number> = {};
    for (const target of targets) {
      if (target.revision_id) {
        counts[target.revision_id] = (counts[target.revision_id] ?? 0) + 1;
      }
    }
    return targets.map((target) => {
      const parsed = parseWeight(target.weightText);
      let revisionError: string | undefined;
      if (!target.revision_id) {
        revisionError = 'Choose a published revision.';
      } else if ((counts[target.revision_id] ?? 0) > 1) {
        revisionError = 'Duplicate revision. Select a distinct revision for each row.';
      }
      return {
        revisionError,
        weightError: parsed.error,
        numericWeight: parsed.numericValue,
        validWeight: parsed.validWeight
      };
    });
  });

  const totalWeight = $derived(rowValidations.reduce((sum, row) => sum + row.numericWeight, 0));
  const hasRowErrors = $derived(rowValidations.some((row) => Boolean(row.revisionError || row.weightError)));
  const panelValidationError = $derived.by(() => {
    if (targets.length === 0) return 'Add at least one revision to configure a split.';
    if (targets.length > maxTargets) return `At most ${maxTargets} revisions can be included in a split.`;
    if (totalWeight !== 100) return `Weights must total 100% (currently ${totalWeight}%).`;
    return '';
  });
  const validTargets = $derived(
    targets.length > 0 && targets.length <= maxTargets && totalWeight === 100 && !hasRowErrors
  );
  const totalBadgeTone = $derived<'success' | 'warning' | 'danger'>(
    validTargets ? 'success' : hasRowErrors || targets.length > maxTargets ? 'danger' : 'warning'
  );

  $effect(() => {
    const current = publication.labels?.[activeLabel];
    if (current && current.length > 0) {
      targets = current.map((t) => ({ revision_id: t.revision_id, weightText: String(t.weight) }));
    } else if (publication.revision_id) {
      targets = [{ revision_id: publication.revision_id, weightText: '100' }];
    } else {
      targets = [];
    }
    error = '';
    resetAcknowledgement();
  });

  const revisionOptions = $derived(revisions.map((rev) => ({ value: rev.id, label: formatRevisionLabel(rev) })));

  function resetAcknowledgement() {
    incompatibleWarning = '';
    allowIncompatible = false;
  }

  function updateWeight(index: number, weightText: string) {
    targets = targets.map((t, i) => (i === index ? { ...t, weightText } : t));
  }

  function addCandidate() {
    const used = new Set(targets.map((t) => t.revision_id));
    const next = revisions.find((r) => !used.has(r.id));
    if (!next) return;
    if (targets.length === 1 && rowValidations[0]?.validWeight === 100) {
      targets = [
        { revision_id: targets[0].revision_id, weightText: '90' },
        { revision_id: next.id, weightText: '10' }
      ];
    } else {
      targets = [...targets, { revision_id: next.id, weightText: '10' }];
    }
    resetAcknowledgement();
  }

  function removeTarget(index: number, origin: HTMLButtonElement) {
    const next = targets.filter((_, i) => i !== index);
    if (next.length === 1) {
      next[0] = { ...next[0], weightText: '100' };
    }
    targets = next;
    resetAcknowledgement();
    void focusAfterRemoval({
      index,
      container: targetsContainer,
      origin,
      fallback: ['.target-select select', '.weight-input input'],
      getItems: () => targetsContainer?.querySelectorAll<HTMLElement>('[data-split-remove]') ?? null
    });
  }

  function applyPreset(primaryWeight: number) {
    if (targets.length !== 2) return;
    targets = [
      { ...targets[0], weightText: String(primaryWeight) },
      { ...targets[1], weightText: String(100 - primaryWeight) }
    ];
  }

  async function saveSplit(key: string, overrideTargets?: PromptLabelTarget[], noticeMsg?: string) {
    if (!canManage || saving || disabled) return;
    let payload: PromptLabelTarget[];
    if (overrideTargets) {
      payload = overrideTargets;
    } else {
      if (!validTargets) {
        error = panelValidationError || 'Resolve the highlighted split errors before saving.';
        return;
      }
      payload = targets.map((t, idx) => ({ revision_id: t.revision_id, weight: rowValidations[idx].validWeight! }));
    }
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
    <SegmentedRadioGroup
      label="Prompt label"
      name={`${panelId}-label`}
      value={activeLabel}
      items={labelItems}
      hideLabel
      disabled={saving}
      onChange={(next) => {
        if (next === 'production' || next === 'staging') activeLabel = next;
      }}
    />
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
        {@const rowValidation = rowValidations[idx]}
        {@const rowRevisionErrorId = `${panelId}-row-${idx}-revision-error`}
        {@const rowWeightErrorId = `${panelId}-row-${idx}-weight-error`}
        <div class="target-entry" data-testid={`split-row-${idx}`}>
          <div class="target-row">
            <div class="target-select">
              <SelectField
                inline
                label={`Revision ${idx + 1}`}
                disabled={!canManage || saving || disabled}
                options={revisionOptions}
                aria-invalid={rowValidation?.revisionError ? 'true' : undefined}
                aria-describedby={rowValidation?.revisionError ? rowRevisionErrorId : undefined}
                onchange={resetAcknowledgement}
                bind:value={target.revision_id}
              />
            </div>
            <div class="weight-input">
              <InputField
                inline
                type="number"
                min="1"
                max="100"
                step="1"
                label={`Weight percent for revision ${idx + 1}`}
                unit="%"
                unitLabel="percent"
                externalErrorId={rowValidation?.weightError ? rowWeightErrorId : undefined}
                disabled={!canManage || saving || disabled}
                value={target.weightText}
                oninput={(e) => updateWeight(idx, e.currentTarget.value)}
              />
            </div>
            <Button
              variant="quiet"
              srContext={`revision ${target.revision_id.slice(0, 8)}`}
              busy={busyKey === `promote:${target.revision_id}`}
              disabled={!canManage || saving || disabled || !target.revision_id}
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
                onclick={(event) => removeTarget(idx, event.currentTarget)}
              >
                Remove
              </Button>
            {/if}
          </div>
          <FieldError id={rowRevisionErrorId} message={rowValidation?.revisionError} />
          <FieldError id={rowWeightErrorId} message={rowValidation?.weightError} />
        </div>
      {/each}
    </div>

    <div class="split-bar" aria-hidden="true">
      {#each rowValidations as row, idx (idx)}
        {#if row.numericWeight > 0}
          <div
            class="split-segment"
            class:secondary={idx % 2 === 1}
            style={`width: ${Math.min(100, Math.max(0, row.numericWeight))}%`}
          >
            {row.numericWeight}%
          </div>
        {/if}
      {/each}
    </div>

    <div class="split-summary">
      <StatusBadge tone={totalBadgeTone} label={`Total: ${totalWeight}%`} />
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

    <FieldError id={`${panelId}-validation`} message={panelValidationError || undefined} />

    {#if incompatibleWarning}
      <Callout tone="warning" live="assertive" title="Incompatible variable schemas detected">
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
    padding-top: var(--space);
  }
  .split-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-tight);
    flex-wrap: wrap;
  }
  .targets-list {
    display: flex;
    flex-direction: column;
    gap: var(--space-tight);
  }
  .target-entry {
    display: flex;
    flex-direction: column;
    gap: calc(var(--space-tight) / 2);
  }
  .target-row {
    display: flex;
    align-items: center;
    gap: var(--space-tight);
    flex-wrap: wrap;
  }
  .target-select {
    flex: 1 1 14rem;
    min-width: 12rem;
  }
  .weight-input {
    width: 6.5rem;
  }
  .split-bar {
    display: flex;
    height: var(--target-min);
    border-radius: var(--radius-field);
    overflow: hidden;
    background: var(--surface-subtle);
    font-size: var(--text-caption);
    font-weight: 600;
    color: var(--primary-foreground);
  }
  .split-segment {
    display: flex;
    align-items: center;
    justify-content: center;
    background: var(--primary);
    transition: width var(--duration-press) var(--ease-out);
  }
  .split-segment.secondary {
    background: var(--split-secondary);
    color: var(--split-secondary-foreground);
  }
  .split-summary {
    display: flex;
    align-items: center;
    gap: var(--space-tight);
    flex-wrap: wrap;
  }
  .presets {
    display: inline-flex;
    gap: calc(var(--space-tight) / 2);
  }
  .ack-checkbox {
    display: flex;
    align-items: flex-start;
    gap: var(--space-tight);
    margin-top: var(--space-tight);
  }
</style>
