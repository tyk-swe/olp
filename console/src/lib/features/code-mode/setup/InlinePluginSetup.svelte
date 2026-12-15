<script lang="ts">
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { pluginKeys } from '#lib/domain/plugins/pluginKeys.js';
  import type { Build } from '#lib/domain/plugins/api.js';
  import Button from '#lib/components/Button.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import CommunityProviders from '../../plugins/builds/CommunityProviders.svelte';
  import ManifestTable from '../../plugins/builds/ManifestTable.svelte';
  import NetworkAccess from '../../plugins/builds/NetworkAccess.svelte';
  import { approveStage, stageQuery, startStage } from '../../plugins/builds/api.js';
  import { stageFields, validateSource, type StageField } from '../../plugins/builds/stage.js';
  import LaunchForm from '../runners/LaunchForm.svelte';
  import RunnerCard from '../runners/RunnerCard.svelte';
  import { runnerQuery } from '../runners/api.js';

  let {
    projectId,
    busy = $bindable(false),
    onActivated
  }: { projectId: string; busy: boolean; onActivated: (id: string) => void } = $props();
  const access = useRole();
  const client = useQueryClient();
  const action = useMutation<StageField>();
  let working = $state(false);
  let approving = $state(false);
  let source = $state('');
  let term = $state('');
  let browsing = $state(false);
  let jobId = $state('');
  let initialBuild = $state('');
  let runnerId = $state('');
  const stage = createQuery(() => stageQuery(jobId));
  const job = $derived(stage.data);
  const runners = createQuery(() => ({ ...runnerQuery(projectId, access.user?.id ?? ''), enabled: !!runnerId }));
  const runner = $derived(
    runners.data?.find(
      (item) => item.id === runnerId && item.project_id === projectId && item.owner_id === access.user?.id
    )
  );
  const refresh = () => runners.refetch();
  $effect(() => {
    busy = working || approving || action.busy;
  });

  async function submit(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    const checked = validateSource(source, false);
    if (!action.check(checked)) return focusFormError(form);
    if (
      !(await action.submit(
        checked.value,
        startStage,
        ({ id }) => {
          jobId = id;
        },
        { serverFields: stageFields }
      ))
    )
      await focusFormError(form);
  }
  function approved(build: Build) {
    initialBuild = build.id;
    jobId = '';
    browsing = false;
    approving = false;
    void client.invalidateQueries({ queryKey: pluginKeys.builds });
  }
</script>

<section class="stack">
  <h3>Magpie plugin account</h3>
  {#if runnerId}
    <QueryView query={runners} loading="Loading runner…" keepOnRefreshError>
      {#if runner}
        <RunnerCard {runner} {refresh} canActivate {onActivated} bind:busy={working} />
      {:else}
        <p role="status">Waiting for the new runner.</p>
        <Button onclick={refresh}>Refresh status</Button>
      {/if}
    </QueryView>
  {:else if jobId}
    <QueryView query={stage} loading="Checking staging status…" keepOnRefreshError>
      {#if job}
        <p role="status">{job.source} · {job.status}</p>
        {#if job.status === 'ready' && job.manifest}
          <h3>Review and approve</h3>
          <ManifestTable manifest={job.manifest} staged />
          <NetworkAccess
            suggestions={job.suggested_origins}
            submit="Approve build"
            bind:busy={approving}
            refresh={stage.refetch}
            onCancel={() => (jobId = '')}
            send={(body, key) => approveStage(jobId, body, key)}
            onSaved={approved}
          />
        {:else if job.error_detail}<p role="alert">{job.error_detail}</p>{/if}
      {/if}
    </QueryView>
    {#if job?.status !== 'ready'}<Button onclick={() => (jobId = '')}>Back to sources</Button>{/if}
  {:else if browsing}
    <form class="stack" novalidate onsubmit={submit}>
      <fieldset class="stack" disabled={action.busy}>
        <InputField
          label="Package or Git URL"
          hint="Enter npm:package@version or git+https://host/repo#ref."
          bind:value={source}
          error={action.fieldErrors.source}
        />
      </fieldset>
      <FormErrorSummary message={action.error || action.fieldErrors.pi} />
      <FormActions submit="Start staging" busy={action.busy} onCancel={() => (browsing = false)} />
    </form>
    <fieldset class="stack" disabled={action.busy}>
      <InputField label="Search community providers" type="search" bind:value={term} />
      <CommunityProviders
        term={term.trim().toLowerCase()}
        stage={(input) => {
          if (input.kind === 'source') {
            source = input.source;
            action.dismiss();
          }
        }}
      />
    </fieldset>
  {:else}
    {#if access.allows('POST /api/v1/code/plugin-stage-jobs')}
      <Button class="self-start" disabled={busy} onclick={() => (browsing = true)}>
        Browse community providers or stage a custom source
      </Button>
    {/if}
    <LaunchForm
      {projectId}
      managed
      {initialBuild}
      bind:busy={working}
      onLaunch={(id) => {
        working = false;
        runnerId = id;
      }}
    />
  {/if}
</section>
