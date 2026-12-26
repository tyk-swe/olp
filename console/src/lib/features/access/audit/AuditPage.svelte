<script lang="ts">
  import SelectField from '#lib/components/SelectField.svelte';
  import DateTimeField from '#lib/components/DateTimeField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import Button from '#lib/components/Button.svelte';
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
  import { auditKeys } from '#lib/features/access/audit/api.js';
  import {
    auditActionLabel,
    auditActionOptions,
    auditResourceTypeLabel,
    auditResourceTypeOptions
  } from '#lib/features/access/audit/auditTaxonomy.js';
  import { normalizeAuditResourceKind } from '#lib/navigation/entityLinks.js';

  import { createQuery } from '@tanstack/svelte-query';
  import { page } from '$app/state';
  import { listAudit } from '#lib/features/access/audit/api.js';
  import { errorMessage } from '#lib/management/http.js';
  import { timeInputType } from '#lib/listing/filters.js';
  import { applyListSearch, syncListWithUrl } from '#lib/listing/urlSync.svelte.js';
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
    const cursor = auditSearch(applied) === auditSearch(listState.applied) ? listState.cursor : undefined;
    return {
      queryKey: auditKeys.page(applied, cursor),
      queryFn: ({ signal }) => listAudit({ ...applied, cursor }, signal),
      placeholderData: (previous) => previous,
      enabled: !urlProblem
    };
  });
  const auditEmpty = $derived(audit.data?.items.length === 0 && listState.history.length === 0);

  const hasMoreFilters = $derived(Boolean(listState.resourceType || listState.resourceId || listState.actorUserId));

  const actionOptions = staticOptions(() =>
    auditActionOptions([listState.action, ...(audit.data?.items.map((event) => event.action) ?? [])])
  );
  const resourceTypeOptions = staticOptions(() =>
    auditResourceTypeOptions([listState.resourceType, ...(audit.data?.items.map((event) => event.resource_type) ?? [])])
  );

  function applyFilters(event: SubmitEvent) {
    event.preventDefault();
    validation = auditProblem(listState, false, listState.applied);
    if (validation) return;
    applyListSearch(listState, auditUrl, auditSearch(auditFilters(listState, listState.applied)));
  }

  function clearFilters() {
    validation = null;
    applyListSearch(listState, auditUrl, '');
  }
</script>

<PageTitle title="Audit" />

<PageHeader title="Audit log">
  {#snippet actions()}
    <Button onclick={() => audit.refetch()} busy={audit.isFetching} disabled={Boolean(urlProblem)}>Refresh</Button>
  {/snippet}
</PageHeader>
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
      </div>
    </Advanced>
  </div>
  <FieldError id="audit-range-error" class="wide" message={filterError ?? undefined} />
  <div class="form-actions wide">
    <Button variant="primary" type="submit">Apply</Button><Button variant="quiet" onclick={clearFilters}>Reset</Button>
  </div>
</form>

{#if !urlProblem}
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
    caption="Audit events, newest first"
    columns={['Occurred', 'Actor', 'Action', 'Resource', 'Outcome', 'Source IP', 'User agent']}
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
</style>
