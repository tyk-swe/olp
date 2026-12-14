<script lang="ts">
  /** Comma-separated tags, as the operator types them. */
  function splitTags(text: string): string[] {
    return text
      .split(',')
      .map((tag) => tag.trim())
      .filter(Boolean);
  }
  import { resolve } from '$app/paths';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import { errorMessage } from '#lib/management/http.js';
  import {
    eligibleTargetTuples,
    missingTargetOperations,
    storedTargetLabel,
    targetUnavailable
  } from './routeTargetModel.js';
  import type { RouteDraftEditorState } from './routeDraftEditor.svelte.js';
  import { lifecycleNotice } from '#lib/features/providers/provider-models/lifecycle.js';
  import type { EditableTarget } from './routeTargetModel.js';
  let { editor }: { editor: RouteDraftEditorState } = $props();
  const inventoryReady = $derived(editor.providerModels.isSuccess);

  function targetNotice(target: EditableTarget) {
    return lifecycleNotice(editor.modelOptions.find((option) => option.id === target.providerModelId)?.lifecycle);
  }
</script>

<section class="card stack-card" aria-labelledby="targets-heading">
  <div class="section-heading">
    <h2 id="targets-heading">Eligible targets</h2>
    <Button onclick={editor.addTarget} disabled={!editor.canManage || !inventoryReady || !editor.modelOptions.length}>
      Add target
    </Button>
  </div>
  {#if editor.providerModels.isError}
    <QueryError
      query={editor.providerModels}
      message={`${errorMessage(editor.providerModels.error)} Target selection is unavailable until the model inventory loads.`}
    />
  {:else if !inventoryReady}
    <p role="status">Loading model inventory…</p>
  {:else if !editor.modelOptions.length}
    <EmptyState title="No enabled models are available">
      {#snippet action()}
        <a class="button button-secondary" href={resolve('models')}> Review model eligibility </a>
      {/snippet}
    </EmptyState>
  {/if}
  {#if editor.fieldErrors.targets}<p class="field-error" role="alert">{editor.fieldErrors.targets}</p>{/if}
  <ol class="targets">
    {#each editor.targets as target, index (index)}
      {@const unavailable = targetUnavailable(target)}
      {@const notice = inventoryReady ? targetNotice(target) : null}
      {@const tuples = inventoryReady ? eligibleTargetTuples(target, editor.modelOptions, editor.operations) : []}
      {@const missing = inventoryReady ? missingTargetOperations(target, editor.modelOptions, editor.operations) : []}
      <li>
        <span class="target-number" aria-hidden="true">{index + 1}</span>
        <div class="target-fields">
          <SelectField
            label="Provider model"
            full
            bind:value={target.providerModelId}
            onchange={editor.touch}
            disabled={!editor.canManage || !inventoryReady}
            options={[
              ...(!editor.modelOptions.some((option) => option.id === target.providerModelId)
                ? [
                    {
                      value: target.providerModelId,
                      label: `${storedTargetLabel(target)}${unavailable || inventoryReady ? ' (unavailable)' : ''}`
                    }
                  ]
                : []),
              ...editor.modelOptions.map((option) => ({ value: option.id, label: option.label }))
            ]}
          />
          <InputField
            label="Priority"
            type="number"
            min="0"
            max="32767"
            bind:value={target.priority}
            oninput={editor.touch}
            disabled={!editor.canManage}
          />
          <InputField
            label="Weight"
            type="number"
            min="1"
            max="1000000"
            bind:value={target.weight}
            oninput={editor.touch}
            disabled={!editor.canManage}
          />
          <InputField
            label="Attempt timeout (ms)"
            type="number"
            min="1"
            bind:value={target.timeoutMs}
            oninput={editor.touch}
            disabled={!editor.canManage}
          />
          <InputField
            label="Selector tags"
            value={(target.tags ?? []).join(', ')}
            placeholder="fast, tools"
            oninput={(event) => {
              target.tags = splitTags(event.currentTarget.value);
              editor.touch();
            }}
            disabled={!editor.canManage}
          />
          <InputField
            label="Shadow sample"
            hint="Mirror this share of requests here; leave empty to serve."
            type="number"
            min="0"
            max="1"
            step="any"
            placeholder="Serves callers"
            value={target.shadowSampleRate ?? ''}
            oninput={(event) => {
              const value = event.currentTarget.value;
              target.shadowSampleRate = value === '' ? null : Number(value);
              editor.touch();
            }}
            disabled={!editor.canManage}
          />
        </div>
        <Button
          variant="quiet"
          icon
          class="remove-target"
          aria-label={`Remove target ${index + 1}`}
          onclick={() => editor.removeTarget(index)}
          disabled={!editor.canManage}
        >
          <NavIcon name="close" size={18} />
        </Button>
        {#if unavailable || inventoryReady}
          <div class:warning={unavailable || missing.length > 0} class="target-eligibility">
            {#if unavailable}<span>
                <strong>Unavailable:</strong> the connection was disabled, or this model left its activated revision. The
                target stays in the route until you remove it.
              </span>{/if}
            {#if tuples.length}
              <span>
                <strong>Certified tuples:</strong>
                {tuples.join(', ')}
              </span>
            {:else if inventoryReady}
              <span> No selected operation has a certified tuple on this target. </span>
            {/if}
            {#if missing.length}
              <span><strong>Missing:</strong> {missing.join(', ')}</span>
            {/if}
          </div>
        {/if}
        {#if notice}
          <p class="target-lifecycle" class:danger={notice.tone === 'danger'}>
            <strong>
              {notice.tone === 'danger' ? 'Retired:' : 'Retiring:'}
            </strong>
            {notice.text}
          </p>{/if}
      </li>
    {/each}
  </ol>
  {#if inventoryReady && editor.routeLifecycleWarnings.length}<div role="status">
      <Callout tone="warning" title="Some targets are deprecated or retiring.">
        {editor.routeLifecycleWarnings.map((warning) => `${warning.label}: ${warning.notice.text}`).join(' ')} Add a replacement
        target before the vendor retires them.
      </Callout>
    </div>{/if}
  {#if inventoryReady && editor.routeEligibilityWarnings.length}<div role="status">
      <Callout tone="warning" title="Route eligibility is incomplete.">
        No selected target has a certified tuple for: {editor.routeEligibilityWarnings.join(', ')}.
      </Callout>
    </div>{/if}
</section>

<style>
  .targets {
    display: grid;
  }
  .targets li {
    display: grid;
    grid-template-columns: 2rem minmax(0, 1fr) var(--control-height-touch);
    gap: 0.75rem;
    align-items: start;
    padding: var(--space) 0;
    border-top: 1px solid var(--border-hairline);
  }
  .target-number {
    display: grid;
    width: 2rem;
    height: 2rem;
    place-items: center;
    margin-top: 1.5rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-pill);
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    font-variant-numeric: tabular-nums;
  }
  .target-fields {
    display: grid;
    grid-column: 2;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 0.75rem;
  }
  .target-fields > :global(.form-field:first-child) {
    grid-column: 1 / -1;
  }
  .targets :global(.remove-target) {
    grid-column: 3;
    grid-row: 1;
    margin-top: 1.375rem;
    color: var(--danger);
  }
  .target-eligibility {
    display: grid;
    grid-column: 2 / -1;
    gap: 0.2rem;
    color: var(--success);
    font-size: var(--text-control-sm);
  }
  .target-eligibility.warning {
    color: var(--warning);
  }
  .target-lifecycle {
    grid-column: 1 / -1;
    color: var(--warning);
    font-size: var(--text-body-sm);
  }
  .target-lifecycle.danger {
    color: var(--danger);
  }

  @media (max-width: 40rem) {
    .targets li {
      grid-template-columns: minmax(0, 1fr) var(--control-height-touch);
    }
    .target-number {
      display: none;
    }
    .target-fields {
      grid-column: 1;
      grid-template-columns: minmax(0, 1fr);
    }
    .targets :global(.remove-target) {
      grid-column: 2;
    }
    .target-eligibility {
      grid-column: 1 / -1;
    }
  }
</style>
