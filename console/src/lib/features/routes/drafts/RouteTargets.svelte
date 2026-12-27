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
  import FieldError from '#lib/components/FieldError.svelte';
  import Advanced from '#lib/components/Advanced.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import { cursorPaginationProps } from '#lib/listing/pagination.js';
  import QueryError from '#lib/components/QueryError.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import { errorMessage } from '#lib/management/http.js';
  import { providerModel, storedTargetLabel, targetUnavailable } from './routeTargetModel.js';
  import type { RouteDraftEditorState } from './routeDraftEditor.svelte.js';
  import { lifecycleNotice } from '#lib/features/providers/provider-models/lifecycle.js';
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import { isWildcardRouteSlug, wildcardRoutePrefix } from '#lib/routeIdentity.js';
  let { editor }: { editor: RouteDraftEditorState } = $props();
  const id = $props.id();
  const inventoryReady = $derived(editor.providerModels.isSuccess);
  const wildcardPrefix = $derived(isWildcardRouteSlug(editor.slug) ? wildcardRoutePrefix(editor.slug) : '');
  let sectionEl = $state<HTMLElement>();
  let targetsListEl = $state<HTMLOListElement>();

  function removeTarget(index: number, origin?: Element | null) {
    editor.removeTarget(index);
    void focusAfterRemoval({
      index,
      origin,
      getItems: () => targetsListEl?.querySelectorAll<HTMLButtonElement>('.remove-target'),
      fallback: [
        () => targetsListEl?.querySelector<HTMLSelectElement>('select'),
        () => sectionEl?.querySelector<HTMLButtonElement>('[data-add-target]')
      ]
    });
  }
</script>

<section class="card stack-card" aria-labelledby="targets-heading" bind:this={sectionEl}>
  <div class="section-heading">
    <h2 id="targets-heading">Targets</h2>
    <Button
      data-add-target
      onclick={editor.addTarget}
      disabled={!editor.canManage || !inventoryReady || !editor.modelOptions.length || editor.targets.length >= 64}
    >
      Add target
    </Button>
  </div>
  {#if wildcardPrefix}
    <p class="wildcard-targets-note" role="status" data-testid="targets-wildcard-notice">
      Wildcard targets: requests under <code>{wildcardPrefix}</code> capture the trailing suffix and route to these targets—fixed
      provider models serve matching suffixes directly, while wildcard targets forward the captured suffix.
    </p>
  {/if}
  <InputField
    type="search"
    label="Find provider models"
    placeholder="Search models or providers"
    maxlength={100}
    bind:value={editor.modelSearch}
    oninput={editor.searchModels.schedule}
    full
  />
  {#if editor.modelPages.cursor || editor.providerModels.data?.nextCursor}
    <CursorPagination
      {...cursorPaginationProps(editor.modelPages, editor.providerModels.data?.nextCursor)}
      label="Target model pages"
    />
  {/if}
  {#if editor.selectedModels.isError}
    <QueryError query={editor.selectedModels} message="Some selected models could not be loaded." />
  {/if}
  {#if editor.providerModels.isError}
    <QueryError
      query={editor.providerModels}
      message={`${errorMessage(editor.providerModels.error)} Target selection is unavailable until the model inventory loads.`}
    />
  {:else if !inventoryReady}
    <Skeleton label="Loading model inventory…" rows={3} />
  {:else if !editor.providerModels.data?.items.some((item) => item.available) && (editor.modelSearch || editor.modelPages.cursor || editor.providerModels.data?.nextCursor)}
    <p role="status">No available models on this page. Try a different search or page.</p>
  {:else if !editor.modelOptions.length}
    <EmptyState title="No enabled models are available">
      Enable at least one provider model before adding route targets.
      {#snippet action()}
        <a class="button button-secondary" href={resolve('models')}> Review model eligibility </a>
      {/snippet}
    </EmptyState>
  {/if}
  <FieldError id={`${id}-targets-error`} message={editor.fieldErrors.targets} />
  <ol
    class="targets"
    aria-describedby={editor.fieldErrors.targets ? `${id}-targets-error` : undefined}
    bind:this={targetsListEl}
  >
    {#each editor.targets as target, index (index)}
      {@const unavailable = targetUnavailable(target)}
      {@const model = providerModel(target, editor.modelOptions)}
      {@const notice = lifecycleNotice(model?.lifecycle)}
      {@const missing =
        model && !editor.behavior.passthrough
          ? editor.operations.filter(
              (operation) => !model.capabilities.some((capability) => capability.operation === operation)
            )
          : []}
      <li>
        <span class="target-number" aria-hidden="true">{index + 1}</span>
        <div class="target-fields">
          <SelectField
            label="Provider model"
            placeholder="Choose a model"
            full
            bind:value={target.providerModelId}
            onchange={editor.touch}
            disabled={!editor.canManage || !inventoryReady}
            options={[
              ...(target.providerModelId && !model
                ? [
                    {
                      value: target.providerModelId,
                      label: `${storedTargetLabel(target)}${unavailable || (inventoryReady && editor.selectedModels.isSuccess) ? ' (unavailable)' : ''}`
                    }
                  ]
                : []),
              ...editor.modelOptions.map((option) => ({ value: option.id, label: option.label }))
            ]}
          />
          {#if editor.targets.length > 1}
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
          {/if}
          <div class="options">
            <Advanced label="Target options">
              <div class="form-grid">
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
                  hint="Leave blank to serve requests normally."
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
            </Advanced>
          </div>
        </div>
        {#if editor.targets.length > 1}
          <Button
            variant="quiet"
            icon
            class="remove-target"
            aria-label={`Remove target ${index + 1}`}
            onclick={(event) => removeTarget(index, event.currentTarget)}
            disabled={!editor.canManage}
          >
            <NavIcon name="close" size={18} />
          </Button>
        {/if}
        {#if unavailable}
          <p class="target-eligibility">This model is no longer available. Choose another provider model.</p>
        {:else if missing.length}
          <p class="target-eligibility">This model does not support {missing.join(', ')}.</p>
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
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 0.75rem;
  }
  .options,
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
    color: var(--warning);
    font-size: var(--text-control-sm);
  }

  .target-lifecycle {
    grid-column: 1 / -1;
    color: var(--warning);
    font-size: var(--text-body-sm);
  }
  .target-lifecycle.danger {
    color: var(--danger);
  }
  .wildcard-targets-note {
    margin: 0;
    padding: 0.5rem 0.75rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface-subtle);
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
  }
  .wildcard-targets-note code {
    color: var(--foreground);
    font-family: var(--font-mono);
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
