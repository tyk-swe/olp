<script lang="ts">
  import { resolve } from '$app/paths';
  import Button from '#lib/components/Button.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import { formatInteger, stateLabel, stateTitle } from '#lib/format.js';
  import { metadataFacts } from '#lib/features/providers/provider-models/modelMetadata.js';
  import { lifecycleNotice } from '#lib/features/providers/provider-models/lifecycle.js';
  import type { ProviderModelInventory } from '#lib/domain/providers/api.js';

  let {
    inventory,
    canManage,
    busy,
    updating,
    eligibilityVersion,
    onEdit,
    onToggle
  }: {
    inventory: ProviderModelInventory[];
    canManage: boolean;
    busy: boolean;
    updating: boolean;
    eligibilityVersion: number;
    onEdit: (entry: ProviderModelInventory) => void;
    onToggle: (entry: ProviderModelInventory, enabled: boolean) => void;
  } = $props();
</script>

<ScrollTable label="Provider models" busy={updating}>
  <table class="data-table">
    <caption class="sr-only">Provider models</caption>
    <thead>
      <tr>
        <th scope="col">Model</th><th scope="col">Provider</th><th scope="col">Context</th><th scope="col">
          Max output
        </th><th scope="col">Capabilities and source</th><th scope="col"> Route eligibility </th><th scope="col">
          Route
        </th>
      </tr>
    </thead><tbody>
      {#each inventory as entry (`${entry.provider_id}-${entry.model.id}`)}
        {@const facts = metadataFacts(entry.metadata)}
        {@const lifecycle = lifecycleNotice(entry.lifecycle)}
        <tr>
          <td>
            <strong>{entry.model.display_name}</strong><br /><code>
              {entry.model.upstream_model}
            </code>{#if lifecycle}<small class="lifecycle-notice" class:danger={lifecycle.tone === 'danger'}>
                {lifecycle.text}
              </small>{/if}{#if facts.length}<details class="model-facts">
                <summary>Upstream metadata</summary>
                <dl>
                  {#each facts as fact (fact.label)}<div>
                      <dt>{fact.label}</dt>
                      <dd>{fact.value}</dd>
                    </div>{/each}
                </dl>
              </details>
            {/if}
          </td>
          <td>
            <a class="table-link" href={resolve(`providers/${entry.provider_id}`)}>
              {entry.provider_name}
            </a>
            <br />
            <span class="badge">{stateLabel(entry.provider_kind)}</span>
          </td>
          <td>{formatInteger(entry.metadata.context_length)}</td>
          <td>{formatInteger(entry.metadata.max_output_tokens)}</td>
          <td>
            <div class="capabilities">
              {#each entry.model.capabilities as capability (`${capability.operation}-${capability.surface}-${capability.mode}`)}<span
                  class:success={capability.source === 'certified'}
                  class="badge"
                >
                  <strong>{stateTitle(capability.operation)}</strong>
                  {stateLabel(capability.surface)} · {stateLabel(capability.mode)} ·
                  {stateLabel(capability.source)}
                </span>{/each}
            </div>
            {#if canManage}
              <Button small variant="quiet" busy={false} disabled={busy || updating} onclick={() => onEdit(entry)}>
                Edit capabilities
              </Button>
            {/if}
          </td>
          <td>
            <label class="check-field">
              {#key `${entry.model.id}:${eligibilityVersion}`}<input
                  type="checkbox"
                  checked={entry.model.enabled}
                  disabled={!canManage || busy || updating}
                  onchange={(event) => onToggle(entry, event.currentTarget.checked)}
                />{/key}<span>
                {entry.model.enabled ? 'Enabled' : 'Disabled'}
              </span>
            </label>
          </td>
          <td>
            {#if entry.model.enabled && entry.available}
              <a class="table-link" href={`${resolve('routes/new')}?model=${encodeURIComponent(entry.model.id)}`}>
                Create route
              </a>
            {/if}
          </td>
        </tr>
      {/each}
    </tbody>
  </table>
</ScrollTable>

<style>
  code {
    font-size: var(--text-caption);
  }
  .model-facts {
    max-width: 22rem;
    margin-top: 0.4rem;
  }
  .model-facts summary {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .model-facts dl {
    display: grid;
    gap: 0.3rem;
    margin-top: 0.5rem;
    font-size: var(--text-caption);
  }
  .model-facts div {
    display: grid;
    grid-template-columns: minmax(0, 9rem) minmax(0, 1fr);
    gap: 0.5rem;
  }
  .model-facts dt {
    color: var(--foreground-muted);
  }
  .model-facts dd {
    overflow-wrap: anywhere;
  }
  .capabilities {
    display: flex;
    max-width: 38rem;
    flex-wrap: wrap;
    gap: 0.35rem;
  }
  .capabilities .badge {
    gap: 0.25rem;
    white-space: normal;
  }
  .lifecycle-notice {
    display: block;
    margin-top: 0.3rem;
    color: var(--warning);
    font-size: var(--text-caption);
  }
  .lifecycle-notice.danger {
    color: var(--danger);
  }
</style>
