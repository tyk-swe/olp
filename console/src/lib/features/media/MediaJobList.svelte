<script lang="ts">
  import { page } from '$app/state';
  import { resolve } from '$app/paths';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { formatDate, stateTitle } from '#lib/format.js';
  import { timeInputType } from '#lib/listing/filters.js';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import { cursorPaginationProps } from '#lib/listing/pagination.js';
  import { errorMessage, type CursorPage } from '#lib/management/http.js';
  import {
    MEDIA_JOB_LIFECYCLES,
    MEDIA_JOB_STATES
  } from '#lib/management/enums.js';
  import { mediaJobTone } from './mediaJobListState.js';
  import type { MediaJob } from './api.js';
  import type { MediaJobListState } from './mediaJobListState.js';

  let {
    listState = $bindable(),
    problem,
    blocked,
    query,
    onApply,
    onClear
  }: {
    listState: MediaJobListState;
    problem: string | null;
    blocked: boolean;
    query: CreateQueryResult<CursorPage<MediaJob>>;
    onApply: (event: SubmitEvent) => void;
    onClear: () => void;
  } = $props();

  const items = $derived(query.data?.items ?? []);
</script>

<form
  class="card filter-bar filters"
  aria-label="Media job filters"
  onsubmit={onApply}
>
  <label class="form-field">
    Route <input bind:value={listState.route} placeholder="All routes" />
  </label>

  <label class="form-field">
    State

    <select bind:value={listState.jobState}>
      <option value="">All states</option>

      {#if listState.jobState && !(MEDIA_JOB_STATES as readonly string[]).includes(listState.jobState)}
        <option value={listState.jobState}>{listState.jobState}</option>
      {/if}{#each MEDIA_JOB_STATES as value (value)}
        <option {value}>{stateTitle(value)}</option>
      {/each}
    </select>
  </label>

  <label class="form-field">
    Lifecycle

    <select bind:value={listState.lifecycle}>
      <option value="">All lifecycles</option>

      {#if listState.lifecycle && !(MEDIA_JOB_LIFECYCLES as readonly string[]).includes(listState.lifecycle)}
        <option value={listState.lifecycle}>{listState.lifecycle}</option>
      {/if}{#each MEDIA_JOB_LIFECYCLES as value (value)}
        <option {value}>{stateTitle(value)}</option>
      {/each}
    </select>
  </label>

  <label class="form-field">
    API key ID

    <input
      bind:value={listState.apiKeyId}
      class="mono"
      placeholder="All keys"
    />
  </label>
  <label class="form-field">
    Provider ID <input
      bind:value={listState.providerId}
      class="mono"
      placeholder="All providers"
    />
  </label>
  <label class="form-field">
    Created after <input
      bind:value={listState.createdAfter}
      type={timeInputType(listState.createdAfter)}
    />
  </label>
  <label class="form-field">
    Created before <input
      bind:value={listState.createdBefore}
      type={timeInputType(listState.createdBefore)}
    />
  </label>
  <div class="form-actions">
    <button class="button button-primary" type="submit">
      Apply filters
    </button><button
      class="button button-secondary"
      type="button"
      onclick={onClear}
    >
      Clear
    </button>
  </div>
</form>
{#if problem}<div class="job-problem">
    <Callout tone="danger">{problem}</Callout>
  </div>{/if}
{#if !blocked}
  <div class="job-results">
    <QueryView
      {query}
      loading="Loading media jobs…"
      failure={errorMessage(query.error, 'Media jobs are unavailable.')}
      updating={query.isPlaceholderData}
      emptyWhen={!query.isPlaceholderData &&
        items.length === 0 &&
        listState.history.length === 0}
    >
      {#snippet empty()}
        <EmptyState title="No matching media jobs">
          No media jobs match these filters.
        </EmptyState>
      {/snippet}
      <div class="job-table-shell">
        <ScrollTable label="Media job results" busy={query.isPlaceholderData}>
          <table class="data-table job-table">
            <caption class="sr-only">Asynchronous media jobs</caption><thead>
              <tr>
                <th scope="col">Route / operation</th><th scope="col">
                  Provider
                </th><th scope="col">State</th><th scope="col">Lifecycle</th><th
                  scope="col"
                >
                  Progress
                </th><th scope="col">Created</th><th scope="col">Updated</th><th
                  scope="col"
                >
                  <span class="sr-only">Actions</span>
                </th>
              </tr>
            </thead><tbody>
              {#each items as job (job.id)}<tr>
                  <td data-label="Route / operation">
                    <strong>{job.route}</strong><small>
                      {stateTitle(job.operation)}
                    </small>
                  </td><td data-label="Provider">
                    {job.provider_name}<small>{job.provider_model}</small><small
                      class="mono"
                    >
                      {job.provider_id}
                    </small>
                  </td><td data-label="State">
                    <StatusBadge
                      label={stateTitle(job.state)}
                      tone={mediaJobTone(job.state)}
                    />
                  </td><td data-label="Lifecycle">
                    {stateTitle(job.lifecycle)}
                  </td><td data-label="Progress">
                    {job.progress_percent == null
                      ? '—'
                      : `${job.progress_percent}%`}
                  </td><td data-label="Created">
                    {formatDate(job.created_at)}
                  </td><td data-label="Updated">
                    {formatDate(job.updated_at)}
                  </td><td class="job-action">
                    <a
                      class="button button-secondary button-sm"
                      href={resolve(`media-jobs/${job.id}${page.url.search}`)}
                    >
                      View
                    </a>
                  </td>
                </tr>
              {/each}
            </tbody>
          </table>
        </ScrollTable>
      </div>
      <CursorPagination
        {...cursorPaginationProps(
          listState,
          query.isPlaceholderData ? null : query.data?.nextCursor
        )}
        label="Media job pages"
      />
    </QueryView>
  </div>
{/if}

<style>
  .job-problem {
    margin-top: 1rem;
  }
  .filters {
    padding: var(--pad-card);
  }
  .filters .form-field {
    flex: 1 1 11rem;
  }
  .job-results {
    margin-top: 1.5rem;
  }
  .job-results :global(.scroll-table) {
    margin-top: 0;
  }
  td strong,
  td small {
    display: block;
  }
  td small {
    color: var(--foreground-muted);
  }
  @media (max-width: 40rem) {
    .job-table-shell :global(.table-shell) {
      overflow: visible;
      border: 0;
      background: transparent;
    }
    .job-table,
    .job-table tbody {
      display: grid;
      gap: 0.75rem;
    }
    .job-table thead {
      position: absolute;
      width: 1px;
      height: 1px;
      overflow: hidden;
      clip: rect(0, 0, 0, 0);
      white-space: nowrap;
    }
    .job-table tbody tr {
      display: grid;
      grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);
      gap: 0.75rem;
      padding: 1rem;
      border: 1px solid var(--border);
      border-radius: var(--radius-card);
      background: var(--surface);
    }
    .job-table tbody td {
      display: block;
      min-width: 0;
      min-height: 0;
      padding: 0;
      border: 0;
      overflow-wrap: anywhere;
    }
    .job-table tbody td::before {
      display: block;
      margin-bottom: 0.25rem;
      color: var(--foreground-muted);
      content: attr(data-label);
      font-size: var(--text-caption);
    }
    :global(.table-shell) .job-table tbody td:first-child {
      position: static;
      max-width: none;
    }
    .job-table tbody td:first-child,
    .job-table tbody .job-action {
      grid-column: 1 / -1;
    }
    .job-table tbody .job-action::before {
      display: none;
    }
    .job-table tbody .job-action .button {
      width: 100%;
    }
  }
</style>
