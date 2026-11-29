<script lang="ts">
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import { formatDate, stateTitle } from '#lib/format.js';
  import { resolve } from '$app/paths';
  import { createQuery } from '@tanstack/svelte-query';
  import { agentQueries } from './queries';

  let { investigationID }: { investigationID: string } = $props();
  const investigation = createQuery(() =>
    agentQueries.investigation(investigationID)
  );
</script>

<PageTitle title="Investigation" />
<PageHeader
  title="Investigation"
  back={{ href: resolve('investigations'), label: 'All investigations' }}
/>
<QueryView
  query={investigation}
  loading="Loading investigation…"
  updating={investigation.isFetching}
>
  {#if investigation.data}
    {@const item = investigation.data}
    <dl class="detail-list">
      <dt>Project</dt>
      <dd><code>{item.project_id}</code></dd>
      <dt>Saved</dt>
      <dd>{formatDate(item.created_at)}</dd>
      <dt>Summary</dt>
      <dd class="summary">{item.summary}</dd>
    </dl>
    <section class="section" aria-labelledby="filters-heading">
      <h2 id="filters-heading">Filters</h2>
      <dl class="detail-list">
        <dt>From</dt>
        <dd>
          {item.filters.from ? formatDate(item.filters.from) : 'Any'}
        </dd>
        <dt>To</dt>
        <dd>
          {item.filters.to ? formatDate(item.filters.to) : 'Any'}
        </dd>
        <dt>Run</dt>
        <dd>
          {#if item.filters.run_id}<a
              class="table-link"
              href={resolve(`activity/runs/${item.filters.run_id}`)}
            >
              <code>{item.filters.run_id}</code>
            </a>
          {:else}
            Any
          {/if}
        </dd>
        <dt>Minimum duration</dt>
        <dd>
          {item.filters.min_duration_ms === undefined
            ? 'Any'
            : `${item.filters.min_duration_ms} ms`}
        </dd>
        <dt>Maximum duration</dt>
        <dd>
          {item.filters.max_duration_ms === undefined
            ? 'Any'
            : `${item.filters.max_duration_ms} ms`}
        </dd>
        <dt>Error</dt>
        <dd>
          {item.filters.error === undefined
            ? 'Any'
            : item.filters.error
              ? 'Error'
              : 'No error'}
        </dd>
        <dt>Tool</dt>
        <dd>{item.filters.tool ?? 'Any'}</dd>
      </dl>
    </section>
    <section class="section" aria-labelledby="evidence-heading">
      <h2 id="evidence-heading">Evidence references</h2>
      <p class="section-help">
        Evidence is accessed separately and may expire under its own retention
        policy.
      </p>
      {#if !item.evidence.length}
        <EmptyState title="No references saved" />
      {:else}
        <ul>
          {#each item.evidence as reference, index (index)}
            <li>
              {stateTitle(reference.kind)}
              {#if reference.kind === 'run'}
                <a
                  class="table-link"
                  href={resolve(`activity/runs/${reference.id}`)}
                >
                  <code>{reference.id}</code>
                </a>
              {:else if reference.kind === 'task'}
                <a
                  class="table-link"
                  href={resolve(`activity/tasks/${reference.id}`)}
                >
                  <code>{reference.id}</code>
                </a>
              {:else if reference.kind === 'delegation'}
                <a
                  class="table-link"
                  href={`${resolve('activity/delegations')}?project_id=${encodeURIComponent(item.project_id)}&delegation_id=${encodeURIComponent(reference.id)}`}
                >
                  <code>{reference.id}</code>
                </a>
              {:else if reference.run_id}
                <a
                  class="table-link"
                  href={reference.kind === 'step' || reference.kind === 'span'
                    ? `${resolve(`activity/runs/${reference.run_id}`)}?${reference.kind}_id=${encodeURIComponent(reference.id)}`
                    : resolve(`activity/runs/${reference.run_id}`)}
                >
                  <code>{reference.id}</code>
                </a>
              {:else}
                <code>{reference.id}</code>
              {/if}
            </li>
          {/each}
        </ul>
        <p class="section-help">
          Links to steps, approvals and spans open their associated run.
        </p>
      {/if}
    </section>
  {/if}
</QueryView>

<style>
  .summary {
    white-space: pre-wrap;
  }

  ul {
    display: grid;
    gap: 0.375rem;
    margin-block: 0.75rem;
  }
</style>
