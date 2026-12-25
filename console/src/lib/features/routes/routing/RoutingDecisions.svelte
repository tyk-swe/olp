<script lang="ts">
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { formatDate, formatInteger, formatTime, stateTitle } from '#lib/format.js';
  import { inputBreakdownRows, orderedRows, type ExplanationRow } from './routingExplanation.js';
  import InteractionInspector from './InteractionInspector.svelte';
  let { rows, showEmpty = true }: { rows: ExplanationRow[]; showEmpty?: boolean } = $props();
  const preview = $derived(rows[0]?.preview);
  const ordered = $derived(orderedRows(rows));
  const attempted = $derived(rows.some((row) => row.attempt !== null));
  const tokens = (value: number) => `${formatInteger(value)} tokens`;
</script>

<section class="routing-decisions" aria-label="Routing explanation">
  {#if preview}
    <p role="status">
      Preview of published release {preview.published_sequence}.
      {#if preview.local_installed_sequence == null}
        This process has no installed release.
      {:else if preview.local_installed_sequence !== preview.published_sequence}
        This process has release {preview.local_installed_sequence} installed.
      {/if}
      Live gateway eligibility may differ.
    </p>
  {/if}
  {#if showEmpty && !attempted}<p role="status">No eligible attempt matches these constraints.</p>{/if}
  {#each ordered as row (row.key)}
    <article class:excluded={!row.eligible || row.attempt === null}>
      <div class="decision-heading">
        <h3>
          {row.attempt !== null ? `Attempt ${row.attempt}` : 'Excluded'} · {row.title}
        </h3>
        {#if row.vendorId || row.strategy}<StatusBadge label={row.vendorId ?? 'Custom'} />{/if}
      </div>
      <p>
        {row.reason
          ? stateTitle(row.reason)
          : row.priority !== null && row.strategy
            ? `Priority ${row.priority} · ${row.strategy} routing`
            : row.priority !== null
              ? `Priority ${row.priority}`
              : 'No reason recorded.'}
      </p>
      <dl class="detail-list">
        <dt>Connection</dt>
        <dd>{row.providerLabel}</dd>
        <dt>Credential slot</dt>
        <dd>{row.credentialSlotId ?? 'Connection authentication'}</dd>
        <dt>Price</dt>
        <dd>
          {#if row.price}{row.price.currency} · input {row.price.input_per_million ?? 'unknown'} / output {row.price
              .output_per_million ?? 'unknown'} per million tokens{#if row.price.unit_price}
              · {row.price.unit_price} per unit{/if}{:else}Unknown{/if}
        </dd>
        <dt>Performance</dt>
        <dd>
          {#if row.performance}{row.performance.latency_ms} ms · {row.performance.output_tokens_per_second ?? 'unknown'} output
            tokens/s · {row.performance.samples} samples (observed {formatTime(row.performance.observed_at)}){:else}Not
            enough recent measurements{/if}
        </dd>
        {#if row.estimate && !row.contextWindow}<dt>Estimated input</dt>
          <dd>{row.estimate}</dd>{/if}
        {#if row.estimatedCost}<dt>Estimated cost</dt>
          <dd>
            {row.estimatedCost.minimum} – {row.estimatedCost.maximum}
            {row.estimatedCost
              .currency}{#if row.estimatedCost.priced_input_tokens != null && row.estimatedCost.reserved_output_tokens != null}
              · upper estimate prices {tokens(row.estimatedCost.priced_input_tokens)} in and reserves {tokens(
                row.estimatedCost.reserved_output_tokens
              )} out{/if}
          </dd>{/if}
        {#if row.maxCost !== undefined}<dt>Cost ceiling</dt>
          <dd>
            {row.maxCost === null
              ? 'Unset'
              : `${row.maxCost} ${row.estimatedCost?.currency ?? row.price?.currency ?? ''}`}
          </dd>{/if}
        {#if row.notes.length}<dt>Adaptive routing</dt>
          <dd>{row.notes.join(' · ')}</dd>{/if}
        <dt>Model facts observed</dt>
        <dd>
          {row.metadataObservedAt ? formatDate(row.metadataObservedAt) : 'Unknown'}
        </dd>
      </dl>
      {#if row.contextWindow}
        {@const { input_breakdown, remaining_tokens, retained_context_unknown } = row.contextWindow}
        <section class="context-window" aria-label="Context window">
          <h4>Context window</h4>
          <dl class="detail-list">
            <dt>Model limit</dt>
            <dd>
              {row.contextLimit == null ? 'Unknown' : tokens(row.contextLimit)}
            </dd>
            <dt>Estimated input</dt>
            <dd>
              {row.estimate ?? 'Unknown'}{#if row.estimate && !input_breakdown}
                · caller estimate{/if}
            </dd>
            <dt>Output reservation</dt>
            <dd>
              {row.contextOutput == null ? 'No bound applied' : tokens(row.contextOutput)}
            </dd>
            <dt>
              {row.contextOutput == null ? 'Headroom after input' : 'Remaining headroom'}
            </dt>
            <dd class:over-limit={remaining_tokens != null && remaining_tokens < 0}>
              {#if remaining_tokens == null}Unknown
              {:else if remaining_tokens < 0}{`${tokens(-remaining_tokens)} over the limit`}
              {:else}{tokens(remaining_tokens)}{/if}
            </dd>
            {#if retained_context_unknown}
              <dt>Provider-held context</dt>
              <dd>Unknown and excluded from the input estimate</dd>
            {/if}
          </dl>
          {#if input_breakdown}
            <h5>Estimated input by category</h5>
            <dl class="detail-list context-breakdown">
              {#each inputBreakdownRows(input_breakdown) as part (part.label)}
                <dt>{part.label}</dt>
                <dd>{formatInteger(part.tokens)}</dd>
              {/each}
            </dl>
          {/if}
        </section>
      {/if}
      <InteractionInspector inspection={row.interaction} incompatibility={row.incompatibility} />
    </article>
  {/each}
</section>

<style>
  article {
    padding: var(--space) 0;
    border-top: 1px solid var(--border-hairline);
  }
  .decision-heading {
    display: flex;
    flex-wrap: wrap;
    gap: 0.75rem;
    align-items: center;
    justify-content: space-between;
  }
  .decision-heading h3 {
    margin: 0;
    font-size: inherit;
    font-weight: 600;
  }
  p {
    margin-top: 0.25rem;
    color: var(--foreground-muted);
  }
  .detail-list {
    gap: 0.35rem 1.5rem;
    margin-top: 0.75rem;
    font-size: var(--text-body-sm);
  }
  .excluded .decision-heading h3 {
    color: var(--foreground-muted);
  }
  .context-window {
    margin: 0.75rem 0;
    padding: var(--space);
    border-radius: var(--radius-item);
    background: var(--surface-subtle);
  }
  h4,
  h5 {
    margin: 0;
    font-size: var(--text-body-sm);
    font-weight: 600;
  }
  h5 {
    margin-top: 0.75rem;
  }
  .context-breakdown {
    font-variant-numeric: tabular-nums;
  }
  .over-limit {
    color: var(--danger);
    font-weight: 600;
  }
</style>
