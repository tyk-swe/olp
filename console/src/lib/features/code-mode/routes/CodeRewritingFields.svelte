<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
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
  const publicNames = $derived(
    Array.from(new Set([...models, ...aliases.map((row) => row.alias.trim()).filter(Boolean)]))
  );

  function primaryFor(publicName: string): string {
    if (models.includes(publicName)) return publicName;
    return aliases.find((row) => row.alias.trim() === publicName)?.target ?? models[0] ?? '';
  }

  function addAlias() {
    aliases = [...aliases, { id: `new-alias-${nextId++}`, alias: '', target: models[0] ?? '' }];
    onchange?.();
  }

  function removeAlias(id: string) {
    aliases = aliases.filter((row) => row.id !== id);
    onchange?.();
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

  function removeModelPool(id: string) {
    modelPools = modelPools.filter((row) => row.id !== id);
    onchange?.();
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

  function removeFallback(row: ModelPoolRow, index: number) {
    modelPools = modelPools.map((item) =>
      item.id === row.id ? { ...item, targets: item.targets.filter((_, idx) => idx !== index) } : item
    );
    onchange?.();
  }
</script>

<div class="rewriting">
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
      <div class="clear-row">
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
    >
      <div class="subhead">
        <strong id={aliasHeadingId}>Exact model aliases</strong>
        <Button small disabled={!models.length} onclick={addAlias}>Add alias</Button>
      </div>
      <FieldError id={aliasErrorId} message={aliasError} />
      {#each aliases as row (row.id)}
        <div class="alias-row">
          <input
            type="text"
            aria-label="Alias name"
            aria-invalid={aliasError ? 'true' : undefined}
            aria-describedby={aliasError ? aliasErrorId : undefined}
            placeholder="team-code"
            value={row.alias}
            oninput={(event) => updateAlias(row.id, { alias: event.currentTarget.value })}
          />
          <span class="arrow">-></span>
          <select
            aria-label="Target native model"
            aria-invalid={aliasError ? 'true' : undefined}
            aria-describedby={aliasError ? aliasErrorId : undefined}
            value={row.target}
            onchange={(event) => updateAlias(row.id, { target: event.currentTarget.value })}
          >
            <option value="">Choose native model</option>
            {#each models as model (model)}
              <option value={model}>{model}</option>
            {/each}
          </select>
          <Button variant="quiet" small aria-label="Remove alias" onclick={() => removeAlias(row.id)}>Remove</Button>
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
    >
      <div class="subhead">
        <strong id={poolHeadingId}>Model recovery pools</strong>
        <Button small disabled={models.length < 2} onclick={addModelPool}>Add recovery pool</Button>
      </div>
      <FieldError id={poolErrorId} message={poolError} />
      {#each modelPools as row (row.id)}
        <div class="pool-card">
          <div class="pool-head">
            <select
              aria-label="Public model"
              aria-invalid={poolError ? 'true' : undefined}
              aria-describedby={poolError ? poolErrorId : undefined}
              value={row.publicModel}
              onchange={(event) => setPoolPublic(row, event.currentTarget.value)}
            >
              {#each publicNames as name (name)}
                <option value={name}>{name}</option>
              {/each}
            </select>
            <Button variant="quiet" small onclick={() => removeModelPool(row.id)}>Remove</Button>
          </div>
          <div class="targets">
            {#each row.targets as target, index (index)}
              <div class="target-row">
                <span class="step-tag">
                  {index === 0 ? 'Primary' : `Fallback ${index}`}
                </span>
                {#if index === 0}
                  <code>{target}</code>
                {:else}
                  <select
                    aria-label={`Fallback ${index} model`}
                    aria-invalid={poolError ? 'true' : undefined}
                    aria-describedby={poolError ? poolErrorId : undefined}
                    value={target}
                    onchange={(event) => updateFallback(row, index, event.currentTarget.value)}
                  >
                    <option value="">Choose fallback model</option>
                    {#each models as model (model)}
                      <option value={model}>{model}</option>
                    {/each}
                  </select>
                  {#if row.targets.length > 2}
                    <Button variant="quiet" small onclick={() => removeFallback(row, index)}>×</Button>
                  {/if}
                {/if}
              </div>
            {/each}
            {#if row.targets.length < models.length}
              <button type="button" class="text-button" onclick={() => addFallback(row)}> + Add fallback model </button>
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
  .pool-head,
  .clear-row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
  }

  .alias-row,
  .target-row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem;
  }

  .alias-row input,
  .alias-row select,
  .target-row select {
    flex: 1 1 9rem;
    min-width: 0;
  }

  .arrow,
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
