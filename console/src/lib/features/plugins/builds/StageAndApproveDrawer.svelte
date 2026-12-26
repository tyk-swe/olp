<script lang="ts">
  import { onMount, untrack } from 'svelte';
  import { createQuery } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import Advanced from '#lib/components/Advanced.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import LiveRefreshControl from '#lib/components/LiveRefreshControl.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { formatBytes, stateTitle } from '#lib/format.js';
  import { type Build, activeBuilds, pluginQueries } from '#lib/domain/plugins/api.js';
  import NetworkAccess from './NetworkAccess.svelte';
  import ManifestTable from './ManifestTable.svelte';
  import { STAGE_POLL_INTERVAL, approveStage, isStaging, startStage, stageQuery } from './api.js';
  import {
    type StageField,
    type StageSource,
    readArchive,
    stageFields,
    validateSource,
    validateUpload
  } from './stage.js';

  let {
    input,
    maxBytes,
    onClose,
    onApproved
  }: { input: StageSource; maxBytes: number; onClose: () => void; onApproved: (build: Build) => void } = $props();
  const initialDraft = untrack(() => ({ source: input.kind === 'source' ? input.source : '', pi: input.pi ?? false }));
  const draft = $state<{ source: string; pi: boolean; file?: File }>({
    source: initialDraft.source,
    pi: initialDraft.pi
  });
  const action = useMutation<StageField>();
  let approving = $state(false);
  let id = $state('');
  let paused = $state(false);
  const query = createQuery(() => stageQuery(id, paused));
  const job = $derived(query.data);
  const builds = createQuery(() => ({
    ...pluginQueries.builds(),
    select: activeBuilds,
    enabled: job?.status === 'ready'
  }));
  const previous = $derived(builds.data?.find((build) => build.manifest.name === job?.manifest?.name));
  const polling = $derived(!!id && !query.isError && !query.isPaused && (query.isPending || isStaging(job)));
  const busy = $derived(action.busy || approving);
  const dirty = $derived(
    !id &&
      input.kind !== 'community' &&
      (input.kind === 'source'
        ? draft.source !== initialDraft.source || draft.pi !== initialDraft.pi
        : Boolean(draft.file) || draft.pi !== initialDraft.pi)
  );

  function started(result: { id: string }) {
    paused = false;
    id = result.id;
  }
  function install() {
    if (input.kind !== 'community' || busy || polling) return;
    paused = false;
    id = '';
    void action.submit({ source: input.source, include_pi: false }, startStage, started);
  }
  function handleClose() {
    paused = false;
    onClose();
  }
  onMount(install);

  async function stage(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    if (input.kind === 'source') {
      const checked = validateSource(draft.source, draft.pi);
      if (!action.check(checked)) return focusFormError(form);
      if (!(await action.submit(checked.value, startStage, started, { serverFields: stageFields })))
        await focusFormError(form);
      return;
    }
    const upload = validateUpload(draft.file, maxBytes);
    if (!action.check(upload)) return focusFormError(form);
    const file = upload.value;
    const saved = await action.submit(
      { filename: file.name, include_pi: draft.pi },
      async (body, key) => startStage({ ...body, archive: await readArchive(file) }, key),
      started,
      { serverFields: stageFields }
    );
    if (!saved) await focusFormError(form);
  }
</script>

<FormDialog
  title={input.kind === 'community' ? `Install ${input.name}` : 'Install provider plugin'}
  {busy}
  {dirty}
  canClose={() => !busy}
  onClose={handleClose}
>
  {#snippet children(close)}
    {#if !id && input.kind === 'community'}
      {#if action.error}
        <FormErrorSummary message={action.error} />
        <Button onclick={install}>Retry</Button>
      {:else}
        <p role="status">Installing…</p>
      {/if}
    {:else if !id}
      <form class="stack" onsubmit={stage} novalidate>
        <fieldset disabled={action.busy} class="stack">
          {#if input.kind === 'source'}
            <InputField
              label="Package or Git URL"
              hint="Use npm:package@version or https://host/repo#ref."
              bind:value={draft.source}
              error={action.fieldErrors.source}
              spellcheck={false}
            />
          {:else}
            <FormField
              label="Provider file"
              hint={`Upload up to ${formatBytes(maxBytes)}.`}
              error={action.fieldErrors.file}
            >
              {#snippet control(attributes)}
                <input
                  {...attributes}
                  type="file"
                  accept=".js,.mjs,.ts,.tgz"
                  onchange={(e) => {
                    action.reset();
                    draft.file = e.currentTarget.files?.[0];
                  }}
                />
              {/snippet}
            </FormField>
          {/if}
          <Advanced open={draft.pi}><CheckField label="Include the pi runtime" bind:checked={draft.pi} /></Advanced>
        </fieldset>
        <FormErrorSummary message={action.error || action.fieldErrors.pi} />
        <FormActions submit="Start staging" busy={action.busy} busyLabel="Starting…" onCancel={close} />
      </form>
    {:else}
      <QueryView {query} loading="Installing…" compact keepOnRefreshError>
        {#if job}
          <div class="stack">
            {#if job.status !== 'ready'}
              <p role="status">
                {isStaging(job) ? 'Installing…' : stateTitle(job.status)}
              </p>
              {#key id}
                <LiveRefreshControl
                  bind:paused
                  active={polling}
                  intervalMs={STAGE_POLL_INTERVAL}
                  refreshing={query.isFetching}
                  lastUpdatedAt={query.dataUpdatedAt}
                  refreshLabel="Refresh status"
                  onRefresh={() => query.refetch()}
                />
              {/key}
            {/if}
            {#if job.logs && job.status !== 'ready'}<Advanced label="Stage logs (redacted)" defer={false}>
                <CodeBlock label="Stage logs" maxHeight="16rem">{job.logs}</CodeBlock>
              </Advanced>{/if}
            {#if job.status === 'failed' || job.status === 'expired'}
              <Callout tone="danger">{job.error_detail || 'Start a new staging job to try again.'}</Callout>
              {#if input.kind === 'community'}<Button onclick={install}>Retry</Button>
              {:else}<Button onclick={() => (id = '')}>Edit source</Button>{/if}
            {:else if job.status === 'ready' && job.manifest}
              <h3>{job.manifest.name} {job.manifest.version}</h3>
              <QueryView query={builds} loading="Checking existing builds…" keepOnRefreshError>
                <Advanced label="Build details" defer={false}>
                  {#if job.bundle_digest}<p>Bundle SHA-256 <code>{job.bundle_digest}</code></p>{/if}
                  <ManifestTable manifest={job.manifest} previous={previous?.manifest} staged />
                  {#if job.logs}<CodeBlock label="Build logs" maxHeight="16rem">{job.logs}</CodeBlock>{/if}
                </Advanced>
                {#if previous}<p>
                    Current access · {previous.egress_mode === 'public_https'
                      ? 'Public HTTPS'
                      : previous.allowed_origins.join(', ') || 'No origins'}
                  </p>{/if}
                <NetworkAccess
                  suggestions={job.suggested_origins}
                  submit={input.kind === 'community' ? 'Approve installation' : 'Approve build'}
                  bind:busy={approving}
                  disabled={builds.isError || builds.isFetching}
                  refresh={builds.refetch}
                  onCancel={close}
                  send={(body, key) => approveStage(id, body, key)}
                  onSaved={onApproved}
                />
              </QueryView>
            {/if}
          </div>
        {/if}
      </QueryView>
    {/if}
  {/snippet}
</FormDialog>

<style>
  code {
    overflow-wrap: anywhere;
  }
</style>
