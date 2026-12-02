<script lang="ts">
  import type { AliasRow, ModelPoolRow } from './drafts';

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

  let nextId = $state(1);
  const publicNames = $derived(
    Array.from(
      new Set([
        ...models,
        ...aliases.map((row) => row.alias.trim()).filter(Boolean)
      ])
    )
  );

  function primaryFor(publicName: string): string {
    if (models.includes(publicName)) return publicName;
    return (
      aliases.find((row) => row.alias.trim() === publicName)?.target ??
      models[0] ??
      ''
    );
  }

  function addAlias() {
    aliases = [
      ...aliases,
      { id: `new-alias-${nextId++}`, alias: '', target: models[0] ?? '' }
    ];
    onchange?.();
  }

  function removeAlias(id: string) {
    aliases = aliases.filter((row) => row.id !== id);
    onchange?.();
  }

  function updateAlias(
    id: string,
    patch: Partial<Pick<AliasRow, 'alias' | 'target'>>
  ) {
    aliases = aliases.map((row) =>
      row.id === id ? { ...row, ...patch } : row
    );
    onchange?.();
  }

  function addModelPool() {
    const chosenPublic =
      publicNames.find(
        (name) => !modelPools.some((pool) => pool.publicModel === name)
      ) ??
      publicNames[0] ??
      '';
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
    const alternate =
      rest.length > 0
        ? rest
        : models.filter((model) => model !== primary).slice(0, 1);
    modelPools = modelPools.map((item) =>
      item.id === row.id
        ? {
            ...item,
            publicModel: nextPublic,
            targets: primary ? [primary, ...alternate] : alternate
          }
        : item
    );
    onchange?.();
  }

  function updateFallback(row: ModelPoolRow, index: number, value: string) {
    modelPools = modelPools.map((item) =>
      item.id === row.id
        ? {
            ...item,
            targets: item.targets.map((target, idx) =>
              idx === index ? value : target
            )
          }
        : item
    );
    onchange?.();
  }

  function addFallback(row: ModelPoolRow) {
    const unused = models.find((model) => !row.targets.includes(model)) ?? '';
    modelPools = modelPools.map((item) =>
      item.id === row.id
        ? { ...item, targets: [...item.targets, unused] }
        : item
    );
    onchange?.();
  }

  function removeFallback(row: ModelPoolRow, index: number) {
    modelPools = modelPools.map((item) =>
      item.id === row.id
        ? { ...item, targets: item.targets.filter((_, idx) => idx !== index) }
        : item
    );
    onchange?.();
  }
</script>

<div class="rewriting">
  <div class="form-field">
    <label for="code-recovery-attempts">Automatic recovery attempts</label>
    <select id="code-recovery-attempts" bind:value={recoveryAttempts}>
      <option value={0}>Disabled (0)</option>
      <option value={1}>1 retry on proven nonexecution</option>
      <option value={2}>2 retries on proven nonexecution</option>
    </select>
    <small>
      Retries another eligible account (or fallback model if configured) only
      when upstream confirms a request did not execute.
    </small>
  </div>

  <label class="check-field">
    <input
      id="code-model-rewriting"
      type="checkbox"
      bind:checked={modelRewriting}
    />
    Enable model aliases & fallback model pools
  </label>

  {#if !modelRewriting && (aliasError || poolError || aliases.length || modelPools.length)}
    {#if aliasError}<p class="field-error">{aliasError}</p>{/if}
    {#if poolError}<p class="field-error">{poolError}</p>{/if}
    {#if aliases.length || modelPools.length}
      <div class="clear-row">
        <small class="muted">
          Existing aliases or fallback pools must be cleared while rewriting is
          disabled.
        </small>
        <button
          type="button"
          class="button button-secondary button-sm"
          onclick={() => {
            aliases = [];
            modelPools = [];
            onchange?.();
          }}
        >
          Clear mappings
        </button>
      </div>
    {/if}
  {/if}

  {#if modelRewriting}
    <div class="subblock">
      <div class="subhead">
        <strong>Exact model aliases</strong>
        <button
          type="button"
          class="button button-secondary button-sm"
          disabled={!models.length}
          onclick={addAlias}
        >
          Add alias
        </button>
      </div>
      {#if aliasError}<p class="field-error">{aliasError}</p>{/if}
      {#each aliases as row (row.id)}
        <div class="alias-row">
          <input
            type="text"
            aria-label="Alias name"
            placeholder="team-code"
            value={row.alias}
            oninput={(event) =>
              updateAlias(row.id, { alias: event.currentTarget.value })}
          />
          <span class="arrow">-></span>
          <select
            aria-label="Target native model"
            value={row.target}
            onchange={(event) =>
              updateAlias(row.id, { target: event.currentTarget.value })}
          >
            <option value="">Choose native model</option>
            {#each models as model (model)}
              <option value={model}>{model}</option>
            {/each}
          </select>
          <button
            type="button"
            class="button button-quiet button-sm"
            aria-label="Remove alias"
            onclick={() => removeAlias(row.id)}
          >
            Remove
          </button>
        </div>
      {:else}
        <small class="muted">
          No aliases yet. Map a stable public name to one of this route’s native
          models.
        </small>
      {/each}
    </div>

    <div class="subblock">
      <div class="subhead">
        <strong>Model recovery pools</strong>
        <button
          type="button"
          class="button button-secondary button-sm"
          disabled={models.length < 2}
          onclick={addModelPool}
        >
          Add recovery pool
        </button>
      </div>
      {#if poolError}<p class="field-error">{poolError}</p>{/if}
      {#each modelPools as row (row.id)}
        <div class="pool-card">
          <div class="pool-head">
            <select
              aria-label="Public model"
              value={row.publicModel}
              onchange={(event) =>
                setPoolPublic(row, event.currentTarget.value)}
            >
              {#each publicNames as name (name)}
                <option value={name}>{name}</option>
              {/each}
            </select>
            <button
              type="button"
              class="button button-quiet button-sm"
              onclick={() => removeModelPool(row.id)}
            >
              Remove
            </button>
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
                    value={target}
                    onchange={(event) =>
                      updateFallback(row, index, event.currentTarget.value)}
                  >
                    <option value="">Choose fallback model</option>
                    {#each models as model (model)}
                      <option value={model}>{model}</option>
                    {/each}
                  </select>
                  {#if row.targets.length > 2}
                    <button
                      type="button"
                      class="button button-quiet button-sm"
                      onclick={() => removeFallback(row, index)}
                    >
                      ×
                    </button>
                  {/if}
                {/if}
              </div>
            {/each}
            {#if row.targets.length < models.length}
              <button
                type="button"
                class="text-button"
                onclick={() => addFallback(row)}
              >
                + Add fallback model
              </button>
            {/if}
          </div>
        </div>
      {:else}
        <small class="muted">
          {models.length < 2
            ? 'Add at least two native models on this route to configure fallback pools.'
            : 'No fallback model pools configured. Recovery keeps the exact model by default.'}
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
  .step-tag,
  .muted {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }

  .pool-card {
    padding: 0.75rem;
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-field);
  }
</style>
