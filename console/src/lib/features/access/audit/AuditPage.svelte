<script lang="ts">
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import { personOptions } from '#lib/domain/users/personOptions.js';
  import Advanced from '#lib/components/Advanced.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { auditKeys } from '#lib/features/access/audit/auditKeys.js';

  import { createQuery } from '@tanstack/svelte-query';
  import { page } from '$app/state';
  import { listAudit } from '#lib/features/access/audit/api.js';
  import { errorMessage } from '#lib/management/http.js';
  import { cursorPaginationProps } from '#lib/listing/pagination.js';
  import { timeInputType } from '#lib/listing/filters.js';
  import {
    applyListSearch,
    syncListWithUrl
  } from '#lib/listing/urlSync.svelte.js';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import { formatDate, stateTitle } from '#lib/format.js';
  import {
    auditFilters,
    auditProblem,
    AUDIT_RANGE_MESSAGE,
    auditActorLabel,
    auditSearch,
    auditUrl,
    readAuditForm
  } from '#lib/features/access/audit/auditListState.js';

  const listState = $state(auditUrl.state(page.url.searchParams));
  let validation = $state<string | null>(null);
  const urlForm = $derived(readAuditForm(page.url.searchParams));
  const urlFilters = $derived(auditFilters(urlForm));
  const urlProblem = $derived(auditProblem(urlForm, true));
  const filterError = $derived(validation ?? urlProblem);
  const rangeError = $derived(filterError === AUDIT_RANGE_MESSAGE);
  syncListWithUrl(listState, auditUrl, { onChange: () => (validation = null) });
  const audit = createQuery(() => {
    const applied = urlFilters;
    const cursor =
      auditSearch(applied) === auditSearch(listState.applied)
        ? listState.cursor
        : undefined;
    return {
      queryKey: auditKeys.page(applied, cursor),
      queryFn: ({ signal }) => listAudit({ ...applied, cursor }, signal),
      placeholderData: (previous) => previous,
      enabled: !urlProblem
    };
  });

  const hasMoreFilters = $derived(
    Boolean(
      listState.resourceType || listState.resourceId || listState.actorUserId
    )
  );

  function applyFilters(event: SubmitEvent) {
    event.preventDefault();
    validation = auditProblem(listState, false, listState.applied);
    if (validation) return;
    applyListSearch(
      listState,
      auditUrl,
      auditSearch(auditFilters(listState, listState.applied))
    );
  }

  function clearFilters() {
    validation = null;
    applyListSearch(listState, auditUrl, '');
  }
</script>

<PageTitle title="Audit" />

<PageHeader
  title="Audit log"
  description="Security-sensitive actions and outcomes. Credentials, prompts, outputs, raw headers, and tool data are never recorded."
>
  {#snippet actions()}
    <button
      class="button button-secondary"
      type="button"
      onclick={() => audit.refetch()}
      disabled={audit.isFetching || Boolean(urlProblem)}
    >
      Refresh
    </button>
  {/snippet}
</PageHeader>
<form
  class="filter-bar filters"
  aria-label="Audit filters"
  onsubmit={applyFilters}
>
  <div class="form-field">
    <label for="audit-action">Action</label>
    <input
      id="audit-action"
      bind:value={listState.action}
      placeholder="All actions"
    />
  </div>
  <div class="form-field">
    <label for="audit-outcome">Outcome</label>
    <select id="audit-outcome" bind:value={listState.outcome}>
      <option value="">
        All outcomes
      </option>{#if listState.outcome && !['success', 'failure'].includes(listState.outcome)}<option
          value={listState.outcome}
        >
          {listState.outcome}
        </option>{/if}<option value="success">Succeeded</option><option
        value="failure"
      >
        Failed
      </option>
    </select>
  </div>
  <div class="form-field">
    <label for="audit-from">From</label>
    <input
      id="audit-from"
      bind:value={listState.occurredAfter}
      type={timeInputType(listState.occurredAfter)}
      aria-invalid={rangeError ? 'true' : undefined}
      aria-describedby={rangeError ? 'audit-range-error' : undefined}
    />
  </div>
  <div class="form-field">
    <label for="audit-to">To</label>
    <input
      id="audit-to"
      bind:value={listState.occurredBefore}
      type={timeInputType(listState.occurredBefore)}
      aria-invalid={rangeError ? 'true' : undefined}
      aria-describedby={rangeError ? 'audit-range-error' : undefined}
    />
  </div>
  <div class="wide">
    <Advanced label="More filters" open={hasMoreFilters}>
      <div class="more-grid">
        <div class="form-field">
          <label for="audit-resource-type">Resource type</label>
          <input
            id="audit-resource-type"
            bind:value={listState.resourceType}
            placeholder="All resource types"
          />
        </div>
        <div class="form-field">
          <label for="audit-resource-id">Resource ID</label>
          <input
            id="audit-resource-id"
            bind:value={listState.resourceId}
            class="mono"
            placeholder="All resources"
          />
        </div>
        <div class="form-field">
          <label for="audit-actor">Done by</label>
          <EntityPicker
            id="audit-actor"
            source={personOptions}
            bind:value={listState.actorUserId}
            emptyLabel="Anyone"
          />
        </div>
      </div>
    </Advanced>
  </div>
  {#if filterError}<p
      class="field-error wide"
      id="audit-range-error"
      role="alert"
    >
      {filterError}
    </p>{/if}
  <div class="form-actions wide">
    <button class="button button-primary" type="submit">Apply</button><button
      class="button button-quiet"
      type="button"
      onclick={clearFilters}
    >
      Reset
    </button>
  </div>
</form>

{#if !urlProblem}
  <QueryView
    query={audit}
    loading="Loading audit events…"
    failure={errorMessage(audit.error, 'Audit events are unavailable.')}
    retryLabel="Try again"
    updating={audit.isPlaceholderData}
    emptyWhen={audit.data?.items.length === 0 && listState.history.length === 0}
  >
    {#snippet empty()}
      <EmptyState title="No audit events">
        Security and configuration changes matching these filters show up here.
      </EmptyState>
    {/snippet}
    <div class="audit-table">
      <ScrollTable label="Audit event results" busy={audit.isPlaceholderData}>
        <table class="data-table">
          <caption class="sr-only">Audit events, newest first</caption><thead>
            <tr>
              <th scope="col">Occurred</th><th scope="col">Actor</th><th
                scope="col"
              >
                Action
              </th><th scope="col">Resource</th><th scope="col">Outcome</th><th
                scope="col"
              >
                Source IP
              </th><th scope="col">User agent</th>
            </tr>
          </thead><tbody>
            {#each audit.data?.items ?? [] as event (event.id)}<tr>
                <td>{formatDate(event.occurred_at)}</td><td>
                  {auditActorLabel(event)}
                </td><td><code>{event.action}</code></td><td>
                  <strong>
                    {event.resource_type}
                  </strong>{#if event.resource_id}<small class="mono">
                      {event.resource_id}
                    </small>{/if}
                </td><td>
                  <StatusBadge
                    label={stateTitle(event.outcome)}
                    tone={event.outcome === 'success' ? 'success' : 'danger'}
                  />
                </td><td class="mono">{event.source_ip ?? '—'}</td><td>
                  {event.user_agent_family ?? '—'}
                </td>
              </tr>{/each}
          </tbody>
        </table>
      </ScrollTable>
    </div>
    <CursorPagination
      {...cursorPaginationProps(
        listState,
        audit.isPlaceholderData ? null : audit.data?.nextCursor
      )}
      label="Audit pages"
    />
  </QueryView>
{/if}

<style>
  .filters > .form-field {
    flex: 1 1 11rem;
  }

  .wide {
    flex-basis: 100%;
  }

  .more-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(11rem, 1fr));
    gap: var(--space);
  }

  .audit-table {
    margin-top: 1.5rem;
  }

  .audit-table :global(.scroll-table) {
    margin-top: 0;
  }

  code {
    font-size: var(--text-caption);
  }

  td strong,
  td small {
    display: block;
  }

  td small {
    margin-top: 0.15rem;
    color: var(--foreground-muted);
  }
</style>
