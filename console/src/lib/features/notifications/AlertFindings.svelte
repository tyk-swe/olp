<script lang="ts">
  import { resolve } from '$app/paths';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import EntityLink from '#lib/components/EntityLink.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import StatusBadge, { type StatusTone } from '#lib/components/StatusBadge.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { formatDate, stateTitle } from '#lib/format.js';
  import { cursorPaginationProps, emptyCursorHistory } from '#lib/listing/pagination.js';
  import { errorMessage } from '#lib/management/http.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    notificationQueries,
    updateAlertFinding,
    type AlertFinding,
    type AlertFindingStatus,
    type RuleEvent
  } from './api';
  import { alertAffectedResource, alertEvidenceSummary, canChangeNotification } from './presentation';
  import { ruleEvents } from './ruleDraft';

  let { canTriage, installationWide }: { canTriage: boolean; installationWide: boolean } = $props();

  const queryClient = useQueryClient();
  const access = useRole();
  const triage = useAction();

  let statusFilter = $state<AlertFindingStatus | ''>('open');
  let eventFilter = $state<RuleEvent | ''>('');
  let pagination = $state(emptyCursorHistory());

  const alerts = createQuery(() =>
    notificationQueries.alerts(
      { ...(statusFilter ? { status: statusFilter } : {}), ...(eventFilter ? { event: eventFilter } : {}) },
      pagination.cursor
    )
  );

  const nextCursor = $derived(alerts.isSuccess && !alerts.isPlaceholderData ? alerts.data.nextCursor : null);

  const statusOptions = [
    { value: 'open', label: 'Open' },
    { value: 'resolved', label: 'Resolved' },
    { value: 'dismissed', label: 'Dismissed' },
    { value: '', label: 'All statuses' }
  ];

  const eventOptions = [
    { value: '', label: 'All events' },
    ...Object.values(ruleEvents).map((def) => ({ value: def.event, label: def.label }))
  ];

  const statusTones: Record<AlertFindingStatus, StatusTone> = {
    open: 'warning',
    resolved: 'success',
    dismissed: 'neutral'
  };

  function canAct(finding: AlertFinding): boolean {
    return canChangeNotification(finding.project_id, { project: canTriage, installation: installationWide });
  }

  function resetPage() {
    pagination = emptyCursorHistory();
  }

  async function setStatus(finding: AlertFinding, nextStatus: AlertFindingStatus) {
    if (!canAct(finding) || triage.busy) return;
    const message =
      nextStatus === 'resolved' ? 'Alert resolved' : nextStatus === 'dismissed' ? 'Alert dismissed' : 'Alert reopened';
    await triage.run(
      () => updateAlertFinding(finding, nextStatus),
      async () => {
        notify(message);
        await queryClient.invalidateQueries({ queryKey: notificationQueries.alertsRoot });
      },
      { key: `${finding.id}:${nextStatus}`, failure: (cause) => errorMessage(cause, 'The alert could not be updated.') }
    );
  }
</script>

{#if triage.error}<Callout tone="danger">{triage.error}</Callout>{/if}

<div class="toolbar alert-filters">
  <SelectField
    compact
    label="Status"
    options={statusOptions}
    value={statusFilter}
    onchange={(event) => {
      statusFilter = event.currentTarget.value as AlertFindingStatus | '';
      resetPage();
    }}
  />
  <SelectField
    compact
    label="Event"
    options={eventOptions}
    value={eventFilter}
    onchange={(event) => {
      eventFilter = event.currentTarget.value as RuleEvent | '';
      resetPage();
    }}
  />
</div>

<QueryTable
  query={alerts}
  rows={alerts.data?.items}
  key={(finding) => finding.id}
  label="Alert findings"
  loading="Loading alerts…"
  failure="Alerts are unavailable."
  busy={alerts.isPlaceholderData}
  emptyTitle={pagination.history.length
    ? 'No alerts on this page'
    : statusFilter === 'open'
      ? 'No open alerts'
      : 'No matching alerts'}
  emptyText={pagination.history.length
    ? 'Go back to the previous page to view earlier alerts.'
    : statusFilter === 'open'
      ? 'Triggered rules appear here automatically even without an external destination.'
      : 'Adjust the status or event filter to view other alert findings.'}
  columns={[
    'Alert',
    'Affected',
    'Evidence',
    'Status',
    'Activity',
    ...(canTriage || installationWide ? [{ label: 'Actions', hidden: true }] : [])
  ]}
>
  {#snippet row(finding)}
    {@const affected = alertAffectedResource(finding)}
    <td>
      <strong>{ruleEvents[finding.event].label}</strong>
      <small>
        <EntityLink kind="notification_rule" id={finding.rule_id} label={finding.rule_name} />
        ·
        {#if finding.project_id}
          <EntityLink kind="project" id={finding.project_id} label={finding.project_name ?? finding.project_id} />
        {:else}
          Installation-wide
        {/if}
      </small>
    </td>
    <td>
      {#if affected.type === 'entity'}
        <EntityLink kind={affected.kind} id={affected.id} label={affected.label} />
      {:else if affected.type === 'route'}
        {#if (affected.path === 'usage' && access.allows('GET /api/v1/usage/summary')) || (affected.path === 'budgets/limit' && access.allows('GET /api/v1/budgets/installation'))}
          <a class="resource-link" href={resolve(affected.path)}>{affected.label}</a>
        {:else}
          {affected.label}
        {/if}
      {:else}
        {affected.label}
      {/if}
    </td>
    <td>{alertEvidenceSummary(finding)}</td>
    <td><StatusBadge label={stateTitle(finding.status)} tone={statusTones[finding.status]} /></td>
    <td>
      <span>{formatDate(finding.last_triggered_at)}</span>
      {#if finding.triaged_by_email && finding.triaged_at}
        <small>{stateTitle(finding.status)} by {finding.triaged_by_email}</small>
      {:else if finding.resolved_at && finding.status === 'resolved'}
        <small>Auto-resolved {formatDate(finding.resolved_at)}</small>
      {:else if finding.first_triggered_at !== finding.last_triggered_at}
        <small>First seen {formatDate(finding.first_triggered_at)}</small>
      {/if}
    </td>
    {#if canTriage || installationWide}
      <td>
        {#if canAct(finding)}
          <div class="row-actions">
            {#if finding.status === 'open'}
              <Button
                variant="quiet"
                small
                busy={triage.key === `${finding.id}:resolved`}
                disabled={triage.busy}
                srContext={ruleEvents[finding.event].label}
                onclick={() => setStatus(finding, 'resolved')}
              >
                Resolve
              </Button>
              <Button
                variant="quiet"
                small
                busy={triage.key === `${finding.id}:dismissed`}
                disabled={triage.busy}
                srContext={ruleEvents[finding.event].label}
                onclick={() => setStatus(finding, 'dismissed')}
              >
                Dismiss
              </Button>
            {:else}
              <Button
                variant="quiet"
                small
                busy={triage.key === `${finding.id}:open`}
                disabled={triage.busy}
                srContext={ruleEvents[finding.event].label}
                onclick={() => setStatus(finding, 'open')}
              >
                Reopen
              </Button>
            {/if}
          </div>
        {/if}
      </td>
    {/if}
  {/snippet}
</QueryTable>

{#if pagination.history.length || nextCursor || alerts.isPlaceholderData}
  <CursorPagination {...cursorPaginationProps(pagination, nextCursor)} label="Alert finding pages" />
{/if}

<style>
  .alert-filters {
    display: flex;
    flex-wrap: wrap;
    justify-content: flex-start;
    gap: 0.75rem;
    align-items: flex-end;
    margin-bottom: 1rem;
  }

  .resource-link {
    color: inherit;
    text-decoration: underline;
    text-decoration-color: var(--border-strong);
    text-underline-offset: 3px;
  }
</style>
