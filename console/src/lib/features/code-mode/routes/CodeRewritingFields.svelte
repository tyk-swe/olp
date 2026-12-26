<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { focusAfterRemoval, handoffFocusOnUnmount } from '#lib/a11y/focusHandoff.js';
  import type { AliasRow, ModelPoolRow } from './routeDraft.js';

  let {
    modelRewriting = $bindable(),
    aliases = $bindable<AliasRow[]>(),
    modelPools = $bindable<ModelPoolRow[]>(),
    recoveryAttempts = $bindable(),
    models,
    aliasError,
    poolError,
    onchange
  }: {
    modelRewriting: boolean;
    aliases: AliasRow[];
    modelPools: ModelPoolRow[];
    recoveryAttempts: number;
    models: readonly string[];
    aliasError?: string;
    poolError?: string;
    onchange?: () => void;
  } = $props();

  const fieldId = $props.id();
  const aliasHeadingId = `${fieldId}-aliases-heading`;
  const aliasErrorId = `${fieldId}-alias-error`;
  const poolHeadingId = `${fieldId}-pools-heading`;
  const poolErrorId = `${fieldId}-pool-error`;
  let nextId = $state(1);
  let rootEl = $state<HTMLDivElement>();
  let aliasSectionEl = $state<HTMLDivElement>();
  let poolSectionEl = $state<HTMLDivElement>();
  const publicNames = $derived(
    Array.from(new Set([...models, ...aliases.map((row) => row.alias.trim()).filter(Boolean)]))
  );
  const modelOptions = $derived(models.map((model) => ({ value: model, label: model })));
  const publicModelOptions = $derived(publicNames.map((name) => ({ value: name, label: name })));

  function primaryFor(publicName: string): string {
    if (models.includes(publicName)) return publicName;
    return aliases.find((row) => row.alias.trim() === publicName)?.target ?? models[0] ?? '';
  }

  function addAlias() {
    aliases = [...aliases, { id: `new-alias-${nextId++}`, alias: '', target: models[0] ?? '' }];
    onchange?.();
  }

  function removeAlias(id: string, index: number, origin?: Element | null) {
    aliases = aliases.filter((row) => row.id !== id);
    onchange?.();
    void focusAfterRemoval({
      index,
      origin,
      container: () => aliasSectionEl,
      getItems: () => aliasSectionEl?.querySelectorAll<HTMLButtonElement>('[data-remove-alias]'),
      fallback: ['[data-add-alias]', () => rootEl?.querySelector<HTMLElement>('#code-model-rewriting')]
    });
  }

  function updateAlias(id: string, patch: Partial<Pick<AliasRow, 'alias' | 'target'>>) {
    aliases = aliases.map((row) => (row.id === id ? { ...row, ...patch } : row));
    onchange?.();
  }

  function addModelPool() {
    const chosenPublic =
      publicNames.find((name) => !modelPools.some((pool) => pool.publicModel === name)) ?? publicNames[0] ?? '';
    const primary = primaryFor(chosenPublic);
    const alternate = models.find((model) => model !== primary) ?? '';
    modelPools = [
      ...modelPools,
      {
        id: `new-pool-${nextId++}`,
        publicModel: chosenPublic,
        targets: alternate ? [primary, alternate] : primary ? [primary] : []
      }
    ];
    onchange?.();
  }

  function removeModelPool(id: string, index: number, origin?: Element | null) {
    modelPools = modelPools.filter((row) => row.id !== id);
    onchange?.();
    void focusAfterRemoval({
      index,
      origin,
      container: () => poolSectionEl,
      getItems: () => poolSectionEl?.querySelectorAll<HTMLButtonElement>('[data-remove-pool]'),
      fallback: ['[data-add-pool]', () => rootEl?.querySelector<HTMLElement>('#code-model-rewriting')]
    });
  }

  function setPoolPublic(row: ModelPoolRow, nextPublic: string) {
    const primary = primaryFor(nextPublic);
    const rest = row.targets.filter((target) => target !== primary);
    const alternate = rest.length > 0 ? rest : models.filter((model) => model !== primary).slice(0, 1);
    modelPools = modelPools.map((item) =>
      item.id === row.id
        ? { ...item, publicModel: nextPublic, targets: primary ? [primary, ...alternate] : alternate }
        : item
    );
    onchange?.();
  }

  function updateFallback(row: ModelPoolRow, index: number, value: string) {
    modelPools = modelPools.map((item) =>
      item.id === row.id
        ? { ...item, targets: item.targets.map((target, idx) => (idx === index ? value : target)) }
        : item
    );
    onchange?.();
  }

  function addFallback(row: ModelPoolRow) {
    const unused = models.find((model) => !row.targets.includes(model)) ?? '';
    modelPools = modelPools.map((item) =>
      item.id === row.id ? { ...item, targets: [...item.targets, unused] } : item
    );
    onchange?.();
  }

  function removeFallback(row: ModelPoolRow, index: number, origin?: Element | null) {
    const targetsEl = origin?.closest('.targets');
    modelPools = modelPools.map((item) =>
      item.id === row.id ? { ...item, targets: item.targets.filter((_, idx) => idx !== index) } : item
    );
    onchange?.();
    void focusAfterRemoval({
      index: Math.max(0, index - 1),
      origin,
      container: () => targetsEl,
      getItems: () => targetsEl?.querySelectorAll<HTMLButtonElement>('[data-remove-fallback]'),
      fallback: ['[data-add-fallback]', 'select']
    });
  }
</script>

<div class="rewriting" bind:this={rootEl}>
  <SelectField
    label="Automatic recovery attempts"
    hint="Retries another account only if upstream confirms non-execution."
    bind:value={recoveryAttempts}
    options={[
      { value: 0, label: 'Disabled (0)' },
      { value: 1, label: '1 retry on proven nonexecution' },
      { value: 2, label: '2 retries on proven nonexecution' }
    ]}
  />

  <CheckField
    id="code-model-rewriting"
    label="Enable model aliases & fallback model pools"
    bind:checked={modelRewriting}
    aria-invalid={!modelRewriting && (aliasError || poolError) ? 'true' : undefined}
    aria-describedby={!modelRewriting
      ? [aliasError && aliasErrorId, poolError && poolErrorId].filter(Boolean).join(' ') || undefined
      : undefined}
  />

  {#if !modelRewriting && (aliasError || poolError || aliases.length || modelPools.length)}
    <FieldError id={aliasErrorId} message={aliasError} />
    <FieldError id={poolErrorId} message={poolError} />
    {#if aliases.length || modelPools.length}
      <div class="clear-row" use:handoffFocusOnUnmount={{ container: () => rootEl, target: '#code-model-rewriting' }}>
        <small class="muted">Save mappings to enable rewriting. Clear them to disable it.</small>
        <Button
          small
          onclick={() => {
            aliases = [];
            modelPools = [];
            onchange?.();
          }}
        >
          Clear mappings
        </Button>
      </div>
    {/if}
  {/if}

  {#if modelRewriting}
    <div
      class="subblock"
      role="group"
      aria-labelledby={aliasHeadingId}
      aria-describedby={aliasError ? aliasErrorId : undefined}
      bind:this={aliasSectionEl}
    >
      <div class="subhead">
        <strong id={aliasHeadingId}>Exact model aliases</strong>
        <Button small data-add-alias disabled={!models.length} onclick={addAlias}>Add alias</Button>
      </div>
      <FieldError id={aliasErrorId} message={aliasError} />
      {#each aliases as row, index (row.id)}
        <div class="alias-row">
          <InputField
            compact
            type="text"
            label="Alias name"
            externalErrorId={aliasError ? aliasErrorId : undefined}
            placeholder="team-code"
            bind:value={() => row.alias, (alias) => updateAlias(row.id, { alias })}
          />
          <span class="arrow" aria-hidden="true">-></span>
          <SelectField
            compact
            label="Target native model"
            externalErrorId={aliasError ? aliasErrorId : undefined}
            placeholder="Choose native model"
            options={modelOptions}
            bind:value={() => row.target, (target) => updateAlias(row.id, { target })}
          />
          <Button
            variant="quiet"
            small
            srContext={row.alias.trim() ? `alias ${row.alias.trim()}` : `alias ${index + 1}`}
            data-remove-alias
            onclick={(event) => removeAlias(row.id, index, event.currentTarget)}
          >
            Remove
          </Button>
        </div>
      {:else}
        <small class="muted">No aliases yet.</small>
      {/each}
    </div>

    <div
      class="subblock"
      role="group"
      aria-labelledby={poolHeadingId}
      aria-describedby={poolError ? poolErrorId : undefined}
      bind:this={poolSectionEl}
    >
      <div class="subhead">
        <strong id={poolHeadingId}>Model recovery pools</strong>
        <Button small data-add-pool disabled={models.length < 2} onclick={addModelPool}>Add recovery pool</Button>
      </div>
      <FieldError id={poolErrorId} message={poolError} />
      {#each modelPools as row, poolIndex (row.id)}
        <div class="pool-card">
          <div class="pool-head">
            <SelectField
              compact
              label="Public model"
              externalErrorId={poolError ? poolErrorId : undefined}
              options={publicModelOptions}
              bind:value={() => row.publicModel, (nextPublic) => setPoolPublic(row, nextPublic)}
            />
            <Button
              variant="quiet"
              small
              srContext={row.publicModel.trim()
                ? `recovery pool ${row.publicModel.trim()}`
                : `recovery pool ${poolIndex + 1}`}
              data-remove-pool
              onclick={(event) => removeModelPool(row.id, poolIndex, event.currentTarget)}
            >
              Remove
            </Button>
          </div>
          <div class="targets">
            {#each row.targets as target, index (index)}
              {#if index === 0}
                <div class="target-row primary-row">
                  <span class="step-tag">Primary</span>
                  <code>{target}</code>
                </div>
              {:else}
                <div class="target-row">
                  <SelectField
                    compact
                    label={`Fallback ${index} model`}
                    externalErrorId={poolError ? poolErrorId : undefined}
                    placeholder="Choose fallback model"
                    options={modelOptions}
                    bind:value={() => target, (value) => updateFallback(row, index, value)}
                  />
                  {#if row.targets.length > 2}
                    <Button
                      variant="quiet"
                      small
                      icon
                      data-remove-fallback
                      aria-label={`Remove fallback ${index} model`}
                      onclick={(event) => removeFallback(row, index, event.currentTarget)}
                    >
                      <NavIcon name="close" size={16} />
                    </Button>
                  {/if}
                </div>
              {/if}
            {/each}
            {#if row.targets.length < models.length}
              <Button
                variant="quiet"
                small
                data-add-fallback
                srContext={row.publicModel.trim()
                  ? `for ${row.publicModel.trim()}`
                  : `for recovery pool ${poolIndex + 1}`}
                onclick={() => addFallback(row)}
              >
                + Add fallback model
              </Button>
            {/if}
          </div>
        </div>
      {:else}
        <small class="muted">
          {models.length < 2
            ? 'Fallback pools require two or more native models.'
            : 'Without a fallback pool, retries use the same model.'}
        </small>
      {/each}
    </div>
  {/if}
</div>

<style>
  .rewriting,
  .subblock,
  .pool-card,
  .targets {
    display: grid;
    gap: 0.625rem;
  }

  .subhead,
  .clear-row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
  }

  .pool-head {
    display: flex;
    flex-wrap: wrap;
    align-items: end;
    justify-content: space-between;
    gap: 0.5rem;
  }

  .alias-row,
  .target-row {
    display: flex;
    flex-wrap: wrap;
    align-items: end;
    gap: 0.5rem;
  }

  .primary-row {
    align-items: center;
  }

  .alias-row > :global(.form-field),
  .pool-head > :global(.form-field),
  .target-row > :global(.form-field) {
    flex: 1 1 9rem;
    min-width: 0;
  }

  .arrow {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    line-height: var(--control-height);
  }

  .step-tag {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }

  .muted {
    font-size: var(--text-caption);
  }

  .pool-card {
    padding: 0.75rem;
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-field);
  }
</style>
