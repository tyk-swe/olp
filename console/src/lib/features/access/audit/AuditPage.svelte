<script lang="ts">
  import SelectField from '#lib/components/SelectField.svelte';
  import DateTimeField from '#lib/components/DateTimeField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import EntityLink from '#lib/components/EntityLink.svelte';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import { staticOptions } from '#lib/components/entityOptions.js';
  import { personOptions } from '#lib/domain/users/api.js';
  import Advanced from '#lib/components/Advanced.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import TruncatedValue from '#lib/components/TruncatedValue.svelte';
  import AuditDiffView from './AuditDiffView.svelte';
  import {
    auditKeys,
    exportAuditCsv,
    exportAuditJsonl,
    listAudit,
    managementTokenOptions,
    type AuditEvent,
    type AuditExportFilters
  } from '#lib/features/access/audit/api.js';
  import {
    auditActionLabel,
    auditActionOptions,
    auditResourceTypeLabel,
    auditResourceTypeOptions
  } from '#lib/features/access/audit/auditTaxonomy.js';
  import { normalizeAuditResourceKind } from '#lib/navigation/entityLinks.js';
  import { useExportController } from '#lib/editing/exportController.svelte.js';

  import { createQuery } from '@tanstack/svelte-query';
  import { errorMessage } from '#lib/management/http.js';
  import { timeInputType } from '#lib/listing/filters.js';
  import { formatDate, stateTitle } from '#lib/format.js';
  import {
    auditList,
    auditSearch,
    AUDIT_RANGE_MESSAGE,
    auditActorLabel
  } from '#lib/features/access/audit/auditListState.js';
  import { SvelteSet } from 'svelte/reactivity';

  const listState = auditList.init();
  const filters = auditList.useFilters(() => listState);
  const rangeError = $derived(filters.problem === AUDIT_RANGE_MESSAGE);
  const audit = createQuery(() => {
    const { applied, cursor } = filters;
    return {
      queryKey: auditKeys.page(applied, cursor),
      queryFn: ({ signal }) => listAudit({ ...applied, cursor }, signal),
      placeholderData: (previous) => previous,
      enabled: !filters.urlProblem
    };
  });
  const auditEmpty = $derived(audit.data?.items.length === 0 && listState.history.length === 0);

  const hasMoreFilters = $derived(
    Boolean(
      listState.resourceType ||
      listState.resourceId ||
      listState.actorType ||
      listState.actorUserId ||
      listState.actorManagementTokenId ||
      listState.sourceIp
    )
  );

  const actionOptions = staticOptions(() =>
    auditActionOptions([listState.action, ...(audit.data?.items.map((event) => event.action) ?? [])])
  );
  const resourceTypeOptions = staticOptions(() =>
    auditResourceTypeOptions([listState.resourceType, ...(audit.data?.items.map((event) => event.resource_type) ?? [])])
  );

  const exports = useExportController({
    csv: { label: 'CSV', fallback: 'The CSV export could not be created.' },
    jsonl: { label: 'JSONL', fallback: 'The JSONL export could not be created.' }
  });
  const expanded = new SvelteSet<string>();

  const appliedExportKey = $derived(auditSearch(filters.applied));
  $effect(() => {
    void appliedExportKey;
    exports.reset();
  });

  function exportFilters(): AuditExportFilters {
    const { limit: _limit, ...rest } = filters.applied;
    void _limit;
    return rest;
  }

  function applyFilters(event: SubmitEvent) {
    event.preventDefault();
    const query = filters.validate();
    if (!query) return;
    exports.reset();
    filters.applySearch(auditSearch(query));
  }

  function resetFilters() {
    exports.reset();
    filters.reset();
  }

  function onExportCsv() {
    void exports.run('csv', {
      fetch: (signal) => exportAuditCsv(exportFilters(), signal),
      filename: 'olp-audit.csv',
      type: 'text/csv'
    });
  }

  function onExportJsonl() {
    void exports.run('jsonl', {
      fetch: (signal) => exportAuditJsonl(exportFilters(), signal),
      filename: 'olp-audit.jsonl',
      type: 'application/x-ndjson'
    });
  }

  function hasDiff(event: AuditEvent): boolean {
    return event.before_value != null || event.after_value != null;
  }

  function toggleExpanded(id: string) {
    if (expanded.has(id)) {
      expanded.delete(id);
    } else {
      expanded.add(id);
    }
  }
</script>

<PageTitle title="Audit" />

<PageHeader title="Audit log">
  {#snippet actions()}
    <Button onclick={onExportCsv} busy={exports.busy('csv')} disabled={Boolean(filters.urlProblem)}>Export CSV</Button>
    <Button onclick={onExportJsonl} busy={exports.busy('jsonl')} disabled={Boolean(filters.urlProblem)}>
      Export JSONL
    </Button>
    <Button onclick={() => audit.refetch()} busy={audit.isFetching} disabled={Boolean(filters.urlProblem)}>
      Refresh
    </Button>
  {/snippet}
</PageHeader>
{#if exports.hasErrors}
  <div class="stack">
    {#each exports.errors as problem (problem.slot)}
      <Callout tone="danger" title={`${problem.label} export failed`}>{problem.message}</Callout>
    {/each}
  </div>
{/if}
<form class="filter-bar filters" aria-label="Audit filters" onsubmit={applyFilters}>
  <FormField label="Action">
    {#snippet control(attributes)}
      <EntityPicker
        {...attributes}
        source={actionOptions}
        bind:value={listState.action}
        emptyLabel="All actions"
        allowCustom
        manualLabel="Enter custom action"
        manualPlaceholder="Enter action name"
      />
    {/snippet}
  </FormField>
  <SelectField label="Outcome" bind:value={listState.outcome}>
    <option value="">
      All outcomes
    </option>{#if listState.outcome && !['success', 'failure'].includes(listState.outcome)}<option
        value={listState.outcome}
      >
        {listState.outcome}
      </option>{/if}<option value="success">Succeeded</option><option value="failure"> Failed </option>
  </SelectField>
  <DateTimeField
    label="From"
    type={timeInputType(listState.occurredAfter)}
    externalErrorId={rangeError ? 'audit-range-error' : undefined}
    bind:value={listState.occurredAfter}
  />
  <DateTimeField
    label="To"
    type={timeInputType(listState.occurredBefore)}
    externalErrorId={rangeError ? 'audit-range-error' : undefined}
    bind:value={listState.occurredBefore}
  />
  <div class="wide">
    <Advanced label="More filters" defer open={hasMoreFilters}>
      <div class="more-grid">
        <FormField label="Resource type">
          {#snippet control(attributes)}
            <EntityPicker
              {...attributes}
              source={resourceTypeOptions}
              bind:value={listState.resourceType}
              emptyLabel="All resource types"
              allowCustom
              manualLabel="Enter custom resource type"
              manualPlaceholder="Enter resource type"
            />
          {/snippet}
        </FormField>
        <InputField label="Resource ID" bind:value={listState.resourceId} class="mono" placeholder="All resources" />
        <SelectField label="Actor type" bind:value={listState.actorType}>
          <option value="">All actor types</option>
          {#if listState.actorType && !['user', 'management_token', 'system'].includes(listState.actorType)}
            <option value={listState.actorType}>{listState.actorType}</option>
          {/if}
          <option value="user">User</option>
          <option value="management_token">Management token</option>
          <option value="system">System</option>
        </SelectField>
        <FormField label="Done by">
          {#snippet control(attributes)}
            <EntityPicker
              {...attributes}
              source={personOptions}
              bind:value={listState.actorUserId}
              emptyLabel="Anyone"
            />
          {/snippet}
        </FormField>
        <FormField label="Management token">
          {#snippet control(attributes)}
            <EntityPicker
              {...attributes}
              source={managementTokenOptions}
              bind:value={listState.actorManagementTokenId}
              emptyLabel="Any token"
              allowCustom
              manualLabel="Enter token ID"
              manualPlaceholder="Token UUID"
            />
          {/snippet}
        </FormField>
        <InputField label="Source IP" bind:value={listState.sourceIp} class="mono" placeholder="Any IP address" />
      </div>
    </Advanced>
  </div>
  <FieldError id="audit-range-error" class="wide" message={filters.problem ?? undefined} />
  <div class="form-actions wide">
    <Button variant="primary" type="submit">Apply</Button><Button variant="quiet" onclick={resetFilters}>Reset</Button>
  </div>
</form>

{#if !filters.urlProblem}
  <QueryTable
    query={audit}
    rows={audit.data?.items}
    key={(event) => event.id}
    label="Audit event results"
    loading="Loading audit events…"
    failure={errorMessage(audit.error, 'Audit events are unavailable.')}
    retryLabel="Try again"
    busy={audit.isPlaceholderData}
    emptyWhen={auditEmpty}
    emptyTitle="No audit events"
    emptyText="Administrative changes and access events will appear here as they occur."
    filtering={Boolean(auditSearch(filters.applied))}
    itemLabel={['audit event', 'audit events']}
    caption="Audit events, newest first"
    columns={['Occurred', 'Actor', 'Action', 'Resource', 'Outcome', 'Source IP', 'User agent', 'Changes']}
    pages={auditEmpty ? undefined : { state: listState, next: audit.data?.nextCursor, label: 'Audit pages' }}
  >
    {#snippet row(event)}
      {@const resourceKind = normalizeAuditResourceKind(event.resource_type)}
      {@const actionLabel = auditActionLabel(event.action)}
      {@const resourceLabel = auditResourceTypeLabel(event.resource_type)}
      <td>{formatDate(event.occurred_at)}</td>
      <td>{auditActorLabel(event)}</td>
      <td>
        <TruncatedValue value={event.action} display={actionLabel} label="Raw audit action" valueMono />
      </td>
      <td>
        <strong>
          <TruncatedValue value={event.resource_type} display={resourceLabel} label="Raw resource type" valueMono />
        </strong>
        {#if event.resource_id}
          <div class="resource-id">
            <EntityLink
              kind={resourceKind}
              id={event.resource_id}
              mono
              copy
              copyAriaLabel={`Copy ${resourceLabel} ID ${event.resource_id}`}
            />
          </div>
        {/if}
      </td>
      <td>
        <StatusBadge label={stateTitle(event.outcome)} tone={event.outcome === 'success' ? 'success' : 'danger'} />
      </td>
      <td class="mono">{event.source_ip ?? '—'}</td>
      <td>{event.user_agent_family ?? '—'}</td>
      <td>
        {#if hasDiff(event)}
          <Button
            variant="quiet"
            small
            aria-expanded={expanded.has(event.id)}
            srContext={`for ${actionLabel} on ${resourceLabel}`}
            onclick={() => toggleExpanded(event.id)}
          >
            {expanded.has(event.id) ? 'Hide diff' : 'View diff'}
          </Button>
        {:else}
          —
        {/if}
      </td>
    {/snippet}
    {#snippet detail(event)}
      {#if hasDiff(event) && expanded.has(event.id)}
        <tr class="diff-row">
          <td colspan="8" class="diff-cell">
            <div class="diff-viewport">
              <AuditDiffView before={event.before_value} after={event.after_value} />
            </div>
          </td>
        </tr>
      {/if}
    {/snippet}
  </QueryTable>
{/if}

<style>
  .filters > :global(.form-field) {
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

  td strong {
    display: block;
  }

  .resource-id {
    margin-top: 0.15rem;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }

  .diff-cell {
    padding: 0;
  }

  .diff-viewport {
    position: sticky;
    z-index: 2;
    left: 0;
    width: 100cqi;
    max-width: 100%;
  }
</style>
