<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import EntityLink from '#lib/components/EntityLink.svelte';
  import EntityName from '#lib/components/EntityName.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import TruncatedValue from '#lib/components/TruncatedValue.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { formatDate, stateTitle } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import { lookupFrom } from '#lib/domain/entityLookup.svelte.js';
  import type { ProjectMembership } from '#lib/domain/projects/api.js';
  import { useAction, useMutation } from '#lib/editing/action.svelte.js';
  import { guardrailQueries } from '#lib/domain/guardrails/api.js';
  import CapturePolicyDialog from './CapturePolicyDialog.svelte';
  import {
    deleteCapturePolicy,
    getCaptureConfiguration,
    listCapturePolicies,
    listCaptureSinkOptions,
    updateCaptureConfiguration,
    updateCapturePolicy,
    type CapturePolicy
  } from './api';
  import type { CapturePolicyField } from './capturePolicyDraft';
  import { observabilityKeys } from './api';
  import { captureSinkOptionLabel } from './presentation';

  let {
    canManageInstallation,
    canManageProjects,
    canMutate,
    ownerOnly,
    memberships = []
  }: {
    canManageInstallation: boolean;
    canManageProjects: boolean;
    canMutate: (project: string | null | undefined) => boolean;
    ownerOnly: boolean;
    memberships?: ProjectMembership[];
  } = $props();

  const queryClient = useQueryClient();
  const projects = lookupFrom({
    get data() {
      return memberships;
    },
    isPending: false,
    isError: false
  });
  const rowAction = useAction();
  const masterAction = useAction();
  const saveAction = useMutation<CapturePolicyField>(() =>
    queryClient.invalidateQueries({ queryKey: observabilityKeys.capturePolicies() })
  );
  const error = $derived(saveAction.error || rowAction.error || masterAction.error);
  const rowsBusy = $derived(saveAction.busy || rowAction.busy);
  const captureConfig = createQuery(() => ({
    queryKey: observabilityKeys.capture(),
    queryFn: ({ signal }) => getCaptureConfiguration(signal)
  }));
  const policies = createQuery(() => ({
    queryKey: observabilityKeys.capturePolicies(),
    queryFn: ({ signal }) => listCapturePolicies(signal)
  }));
  const sinkOptions = createQuery(() => ({
    queryKey: observabilityKeys.captureSinks(),
    queryFn: ({ signal }) => listCaptureSinkOptions(signal)
  }));
  const redactors = createQuery(() => ({
    ...guardrailQueries.definitions(),
    enabled: canManageProjects || canManageInstallation
  }));
  let editorOpen = $state(false);
  let editingPolicy = $state<CapturePolicy | null>(null);

  function openEditor(policy: CapturePolicy | null) {
    if (saveAction.busy) return;
    saveAction.reset();
    rowAction.dismiss();
    masterAction.dismiss();
    editingPolicy = policy;
    editorOpen = true;
  }

  function closeEditor() {
    editorOpen = false;
    editingPolicy = null;
  }

  function saved(updated: boolean) {
    closeEditor();
    notify(updated ? 'Capture policy updated' : 'Capture policy created');
  }

  async function toggleMaster() {
    if (!ownerOnly || !captureConfig.data) return;
    rowAction.dismiss();
    saveAction.dismiss();
    const config = captureConfig.data;
    await masterAction.run(
      () => updateCaptureConfiguration(config, { enabled: !config.enabled }),
      async () => {
        await queryClient.invalidateQueries({ queryKey: observabilityKeys.capture() });
      },
      { key: 'master', failure: (cause) => errorMessage(cause, 'Capture could not be changed.') }
    );
  }

  async function togglePolicy(policy: CapturePolicy) {
    if (!canMutate(policy.project_id)) return;
    masterAction.dismiss();
    saveAction.dismiss();
    await rowAction.run(
      () => updateCapturePolicy(policy, { enabled: !policy.enabled }),
      async () => {
        await queryClient.invalidateQueries({ queryKey: observabilityKeys.capturePolicies() });
      },
      {
        key: `toggle:${policy.id}`,
        failure: (cause) => errorMessage(cause, 'The capture policy could not be updated.')
      }
    );
  }

  async function removePolicy(policy: CapturePolicy) {
    if (!canMutate(policy.project_id)) return;
    if (
      !(await confirmAction({
        title: 'Delete capture policy?',
        body: 'Matching prompts and responses stop being captured to this sink.',
        confirmLabel: 'Delete policy',
        danger: true
      }))
    )
      return;
    masterAction.dismiss();
    saveAction.dismiss();
    await rowAction.run(
      () => deleteCapturePolicy(policy),
      async () => {
        notify('Capture policy deleted.');
        await queryClient.invalidateQueries({ queryKey: observabilityKeys.capturePolicies() });
      },
      {
        key: `delete:${policy.id}`,
        failure: (cause) => errorMessage(cause, 'The capture policy could not be deleted.')
      }
    );
  }

  function sinkOptionLabel(id: string) {
    const option = (sinkOptions.data ?? []).find((sink) => sink.export_sink_id === id);
    return option ? captureSinkOptionLabel(option) : id;
  }
</script>

{#if error && !editorOpen}<Callout tone="danger">{error}</Callout>{/if}

<div class="warning">
  <Callout tone="warning">
    Policies without redactors capture <strong>unredacted</strong> content. Local detectors cannot guarantee all secrets or
    PII are removed.
  </Callout>
</div>
<QueryView query={captureConfig} loading="Loading capture…" errorTitle="Capture settings are unavailable." compact>
  {#if captureConfig.data}
    <div class="toolbar">
      <p class="section-help">
        Installation capture is {captureConfig.data.enabled ? 'enabled' : 'disabled'}.
        {#if !ownerOnly}Only the installation owner can change this.{/if}
      </p>
      {#if ownerOnly}
        <Button small busy={masterAction.busy} onclick={toggleMaster}>
          {captureConfig.data.enabled ? 'Disable capture' : 'Enable capture'}
        </Button>
      {/if}
    </div>
  {/if}
</QueryView>

{#if editorOpen}
  <CapturePolicyDialog
    action={saveAction}
    {editingPolicy}
    {canManageInstallation}
    sinkOptions={sinkOptions.data ?? []}
    redactors={redactors.data ?? []}
    {canMutate}
    onClose={closeEditor}
    {saved}
  />
{/if}

{#if canManageProjects || canManageInstallation}
  <div class="toolbar">
    <div class="page-actions"><Button variant="primary" onclick={() => openEditor(null)}>New policy</Button></div>
  </div>
{/if}

{#snippet emptyAction()}
  {#if canManageProjects || canManageInstallation}
    <Button variant="primary" onclick={() => openEditor(null)}>New policy</Button>
  {/if}
{/snippet}

<QueryTable
  query={policies}
  rows={policies.data}
  key={(policy) => policy.id}
  label="Capture policies"
  loading="Loading capture policies…"
  errorTitle="Capture policies are unavailable."
  emptyTitle="No capture policies yet"
  emptyText="Create a capture policy to sample and export prompts or responses to a telemetry sink."
  {emptyAction}
  columns={['Scope', 'Sink', 'Ratio', 'Includes', 'Redactors', 'State', 'Expires', { label: 'Actions', hidden: true }]}
>
  {#snippet row(policy)}
    {@const projectName = projects.name(policy.project_id)}
    <td>
      <span class="scope-cell">
        {#if !policy.project_id}
          Installation-wide
        {:else if projectName}
          <EntityLink
            kind="project"
            id={policy.project_id}
            label={projectName}
            copy
            copyAriaLabel={`Copy project ID ${policy.project_id}`}
          />
        {:else}
          <EntityName id={policy.project_id} lookup={projects} inline />
        {/if}
        {#if policy.route_slug}
          <span aria-hidden="true">·</span>
          <EntityLink kind="route" id={policy.route_slug} label={policy.route_slug} mono />
        {/if}
      </span>
    </td>
    <td>{sinkOptionLabel(policy.sink)}</td>
    <td><span class="mono">{policy.sample_ratio}</span></td>
    <td>{stateTitle(policy.include.join(', '))}</td>
    <td>
      {#if policy.redact.length}
        <ol>
          {#each policy.redactor_revisions ?? [] as pin (pin.revision_id)}
            <li>
              <TruncatedValue
                value={pin.revision_id}
                display={`${pin.name} · revision ${pin.revision}`}
                label={`${pin.name} revision ${pin.revision} ID`}
                valueMono
              />
            </li>
          {/each}
        </ol>
      {:else}Unredacted{/if}
    </td>
    <td>
      {#if policy.enabled}<StatusBadge tone="success" label="Enabled" />
      {:else}<StatusBadge label="Disabled" />{/if}
    </td>
    <td>
      {#if policy.expires_at}<time datetime={policy.expires_at}>{formatDate(policy.expires_at)}</time>
      {:else}Never{/if}
    </td>
    <td>
      {#if canMutate(policy.project_id)}
        <div class="page-actions">
          <Button
            small
            variant="quiet"
            disabled={rowsBusy}
            busy={false}
            srContext={`capture policy for ${sinkOptionLabel(policy.sink)}`}
            onclick={() => openEditor(policy)}
          >
            Edit
          </Button>
          <Button
            small
            variant="quiet"
            disabled={rowsBusy}
            busy={rowAction.key === `toggle:${policy.id}`}
            srContext={`capture policy for ${sinkOptionLabel(policy.sink)}`}
            onclick={() => togglePolicy(policy)}
          >
            {policy.enabled ? 'Disable' : 'Enable'}
          </Button>
          <Button
            small
            variant="quiet"
            disabled={rowsBusy}
            busy={rowAction.key === `delete:${policy.id}`}
            srContext={`capture policy for ${sinkOptionLabel(policy.sink)}`}
            onclick={() => removePolicy(policy)}
          >
            Delete
          </Button>
        </div>
      {/if}
    </td>
  {/snippet}
</QueryTable>

<style>
  .warning {
    margin-top: 1.5rem;
  }

  .scope-cell {
    display: inline-flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.35rem;
  }

  ol {
    padding-left: 1.25rem;
    list-style: decimal;
  }
</style>
