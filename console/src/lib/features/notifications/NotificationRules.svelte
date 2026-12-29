<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import EntityLink from '#lib/components/EntityLink.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import ConfirmAction from '#lib/components/ConfirmAction.svelte';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { errorMessage } from '#lib/management/http.js';
  import { canChangeNotification, configurationLabel, subjectLabel, windowLabel } from './presentation';
  import { useAction, useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import NotificationRuleDialog from './NotificationRuleDialog.svelte';
  import NotificationRuleEditRow from './NotificationRuleEditRow.svelte';
  import RuleSilenceEditor from './RuleSilenceEditor.svelte';
  import { notificationQueries, createRule, deleteRule, updateRule, type Rule } from './api';
  import {
    ruleEvents,
    newRuleDraft,
    resetRuleDraft,
    createRuleInput,
    type RuleDraft,
    newRuleConfiguration,
    validateRuleChange,
    ruleRowServerFields,
    ruleServerFields,
    type RuleConfigurationDraft,
    type RuleField
  } from './ruleDraft';
  import { apiKeyQueries } from '#lib/domain/api-keys/api.js';
  import { budgetGroupQueries } from '#lib/domain/budget-groups/api.js';
  import { projectQueries } from '#lib/domain/projects/api.js';
  import { organizationQueries } from '#lib/domain/organizations/api.js';
  import { aggregateBudgetKeys, getBudget } from '#lib/features/budgets/api.js';
  const queryClient = useQueryClient();
  let {
    canManage,
    installationWide,
    canDelete
  }: { canManage: boolean; installationWide: boolean; canDelete: boolean } = $props();
  const canChange = (rule: Rule) =>
    canChangeNotification(rule.project_id, { project: canManage, installation: installationWide });
  let creating = $state(false);
  const create = useMutation<RuleField>();
  const edit = useAction<RuleField>();
  const toggle = useAction();
  const problem = $derived(create.error || edit.error || toggle.error);
  const destinations = createQuery(notificationQueries.destinations);
  const rules = createQuery(notificationQueries.rules);
  const apiKeys = createQuery(apiKeyQueries.all);
  const groups = createQuery(budgetGroupQueries.all);
  const projects = createQuery(() => ({
    ...projectQueries.memberships(),
    enabled: creating && draft.event === 'budget.threshold' && draft.subjectKind === 'project'
  }));
  const organizations = createQuery(() => ({
    ...organizationQueries.all(),
    enabled: creating && installationWide && draft.event === 'budget.threshold' && draft.subjectKind === 'organization'
  }));
  const installationBudget = createQuery(() => ({
    queryKey: aggregateBudgetKeys.detail('installation'),
    queryFn: ({ signal }) => getBudget(undefined, signal),
    enabled: creating && installationWide && draft.event === 'budget.threshold' && draft.subjectKind === 'installation'
  }));

  let draft = $state<RuleDraft>(newRuleDraft('budget.threshold'));
  const ruleEvent = $derived(draft.event);
  const ruleProjectScoped = $derived(
    ruleEvents[ruleEvent].scope === 'project' &&
      !(
        draft.event === 'budget.threshold' &&
        (draft.subjectKind === 'installation' || draft.subjectKind === 'organization')
      )
  );

  const subjectOptions = $derived.by((): readonly { id: string; name: string }[] => {
    if (draft.event === 'budget.threshold') {
      if (draft.subjectKind === 'budget_group') {
        return (groups.data ?? []).filter((group) => (group.project_id ?? null) === (draft.projectId || null));
      }
      if (draft.subjectKind === 'project') {
        const list = (projects.data ?? []).map((item) => ({ id: item.id, name: item.name }));
        return draft.projectId ? list.filter((item) => item.id === draft.projectId) : list;
      }
      if (draft.subjectKind === 'organization') {
        return (organizations.data ?? []).map((org) => ({ id: org.id, name: org.name }));
      }
      if (draft.subjectKind === 'installation') {
        return installationBudget.data?.subject_id
          ? [{ id: installationBudget.data.subject_id, name: 'Installation' }]
          : [];
      }
    }
    return (apiKeys.data ?? []).filter((key) => (key.project_id ?? null) === (draft.projectId || null));
  });
  const destinationScopeProjectId = $derived(
    draft.event === 'budget.threshold' && draft.subjectKind === 'project'
      ? draft.subjectId || draft.projectId || null
      : ruleProjectScoped
        ? draft.projectId || null
        : null
  );
  const destinationOptions = $derived(
    (destinations.data ?? []).filter((destination) => (destination.project_id ?? null) === destinationScopeProjectId)
  );

  $effect(() => {
    const current = draft;
    if (
      current.event === 'budget.threshold' &&
      current.subjectKind === 'installation' &&
      !current.subjectId &&
      subjectOptions.length === 1
    ) {
      draft = { ...current, subjectId: subjectOptions[0].id };
      return;
    }
    if (
      'subjectId' in current &&
      current.subjectId &&
      !subjectOptions.some((subject) => subject.id === current.subjectId)
    )
      draft = { ...current, subjectId: '' };

    if (draft.destinationId && !destinationOptions.some((destination) => destination.id === draft.destinationId))
      draft.destinationId = '';
  });

  async function submitRule(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    if (!canManage || create.busy || !draft.name.trim() || ('subjectId' in draft && !draft.subjectId)) return;
    const checked = createRuleInput(draft);
    if (!create.check(checked)) return focusFormError(form);
    const created = await create.submit(
      checked.value,
      createRule,
      async () => {
        draft = resetRuleDraft(draft);
        creating = false;
        notify('Rule created');
        await queryClient.invalidateQueries({ queryKey: notificationQueries.root }, { throwOnError: true });
      },
      {
        acceptPrefix: 'Rule created, but refreshing failed.',
        fallback: 'The rule could not be created.',
        serverFields: ruleServerFields
      }
    );
    if (!created) await focusFormError(form);
  }

  let editingRule = $state.raw<Rule | null>(null);
  let editRuleName = $state('');
  let editRuleDestinationId = $state('');

  let editConfiguration = $state<RuleConfigurationDraft>(newRuleConfiguration('budget.threshold'));

  let table = $state<HTMLTableElement>();

  function startRuleEdit(rule: Rule) {
    if (edit.busy || !canChange(rule)) return;
    editingRule = rule;
    editRuleName = rule.name;
    editRuleDestinationId = rule.destination_id ?? '';
    editConfiguration = newRuleConfiguration(rule.event, rule.configuration ?? {});
    edit.reset();
  }

  async function saveRule(rule: Rule) {
    if (!canChange(rule) || edit.busy || !editRuleName.trim()) return;
    const current = editingRule;
    if (!current || current.id !== rule.id) return;
    const checked = validateRuleChange(editRuleName, editRuleDestinationId, editConfiguration);
    if (!edit.check(checked)) return focusFormError(table);
    const saved = await edit.run(
      () => updateRule(current, checked.value),
      async () => {
        editingRule = null;
        notify('Rule updated.');
        await queryClient.invalidateQueries({ queryKey: notificationQueries.root }, { throwOnError: true });
      },
      {
        acceptPrefix: 'Rule updated, but refreshing failed.',
        fallback: 'The rule could not be updated.',
        serverFields: ruleRowServerFields
      }
    );
    if (!saved) await focusFormError(table);
  }

  async function toggleRule(rule: Rule) {
    if (!canChange(rule)) return;
    await toggle.run(
      () => updateRule(rule, { enabled: !rule.enabled }),
      () => queryClient.invalidateQueries({ queryKey: notificationQueries.root }),
      { key: rule.id, failure: (cause) => errorMessage(cause, 'The rule could not be updated.') }
    );
  }
</script>

{#if problem && !creating}<Callout tone="danger">{problem}</Callout>{/if}

{#if canManage}<div class="toolbar">
    <div class="page-actions">
      <Button
        variant="primary"
        onclick={() => {
          create.dismiss();
          creating = true;
        }}
      >
        New rule
      </Button>
    </div>
  </div>{/if}
{#if creating}
  <NotificationRuleDialog
    bind:draft
    busy={create.busy}
    error={problem}
    errors={create.fieldErrors}
    {installationWide}
    {subjectOptions}
    {destinationOptions}
    onClose={() => (creating = false)}
    onSubmit={submitRule}
  />
{/if}

<QueryTable
  emptyText="Create a rule to send notifications when a threshold is reached."
  query={rules}
  rows={rules.data}
  key={(rule) => rule.id}
  label="Notification rules"
  loading="Loading rules…"
  updating={rules.isFetching}
  busy={rules.isFetching}
  failure="Rules are unavailable."
  keepOnRefreshError
  emptyWhen={!(rules.data ?? []).length}
  emptyTitle="No alert rules yet"
  bind:table
  columns={[
    'Name',
    'Event',
    'Subject',
    'Window',
    'Configuration',
    'Destination',
    'Enabled',
    ...(canManage || installationWide ? [{ label: 'Actions', hidden: true }] : [])
  ]}
>
  {#snippet emptyAction()}
    {#if canManage}
      <Button
        variant="primary"
        onclick={() => {
          create.dismiss();
          creating = true;
        }}
      >
        New rule
      </Button>
    {/if}
  {/snippet}
  {#snippet row(rule)}
    {#if editingRule?.id === rule.id}
      <NotificationRuleEditRow
        {rule}
        bind:name={editRuleName}
        bind:destinationId={editRuleDestinationId}
        bind:configuration={editConfiguration}
        destinations={destinations.data ?? []}
        busy={edit.busy}
        errors={edit.fieldErrors}
        onSave={() => saveRule(rule)}
        onCancel={() => (editingRule = null)}
      />
    {:else}
      <td>
        <strong>{rule.name}</strong><small>
          {#if rule.project_id}
            <EntityLink kind="project" id={rule.project_id} label={rule.project_name ?? rule.project_id} />
          {:else}
            Installation-wide
          {/if}
        </small>
      </td><td>{ruleEvents[rule.event].label}</td><td>
        {#if rule.event === 'provider.grant.lapsed'}
          Every provider
        {:else if rule.subject_id}
          {rule.subject_kind === 'api_key' ? 'API key' : 'Budget group'} ·
          <EntityLink
            kind={rule.subject_kind === 'api_key' ? 'api_key' : 'budget_group'}
            id={rule.subject_id}
            label={rule.subject_name ?? rule.subject_id}
          />
        {:else}
          {subjectLabel(rule)}
        {/if}
      </td><td>{windowLabel(rule.window_kind)}</td><td>
        {configurationLabel(rule)}
      </td><td>
        {#if rule.destination_id && rule.destination_name}
          <EntityLink kind="notification_destination" id={rule.destination_id} label={rule.destination_name} />
        {:else}
          In-app only
        {/if}
      </td><td>
        {rule.enabled ? 'Yes' : 'No'}
      </td>{#if canManage || installationWide}<td>
          {#if canChange(rule)}<div class="row-actions">
              <Button
                busy={false}
                variant="quiet"
                small
                disabled={edit.busy}
                srContext={rule.name}
                onclick={() => startRuleEdit(rule)}
              >
                Edit
              </Button><Button
                busy={toggle.key === rule.id}
                variant="quiet"
                small
                disabled={toggle.busy}
                srContext={rule.name}
                onclick={() => toggleRule(rule)}
              >
                {rule.enabled ? 'Disable' : 'Enable'}
              </Button>
              {#if canDelete}<ConfirmAction
                  small
                  danger
                  label="Delete rule"
                  description={`Delete ${rule.name}. Referenced resources cannot be deleted.`}
                  identity={`${rule.id}:${rule.etag}`}
                  run={(requestId) => deleteRule(rule, requestId)}
                  done={async () => {
                    await queryClient.invalidateQueries({ queryKey: notificationQueries.root });
                  }}
                />{/if}
            </div>{/if}
        </td>{/if}
    {/if}
  {/snippet}
  {#snippet detail(rule)}
    {#if editingRule?.id === rule.id && editingRule.event === 'route.latency' && editingRule.project_id && (destinations.data ?? []).some((destination) => destination.id === editingRule?.destination_id && destination.type === 'webhook')}
      {@const destinationChanged = editRuleDestinationId !== (editingRule.destination_id ?? '')}
      <tr>
        <td colspan="8">
          {#if destinationChanged}
            <small>Save or undo the destination change before editing the silence.</small>
          {/if}
          <RuleSilenceEditor
            rule={editingRule}
            disabled={edit.busy || destinationChanged}
            saved={async (value) => {
              if (editingRule?.id === value.id) editingRule = value;
              await queryClient.invalidateQueries({ queryKey: notificationQueries.rules().queryKey });
            }}
          />
        </td>
      </tr>
    {/if}
  {/snippet}
</QueryTable>
