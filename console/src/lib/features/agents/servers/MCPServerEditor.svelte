<script lang="ts">
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import FormRequiredLegend from '#lib/components/FormRequiredLegend.svelte';
  import { untrack } from 'svelte';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { guardUnsavedChanges, hasChanges } from '#lib/editing/unsavedChanges.js';
  import { shortDigest } from '#lib/format.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import ConflictNotice from '#lib/components/ConflictNotice.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import { registerFormDialogGuard } from '#lib/components/FormDialog.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import { listMCPExecutables } from './executablesApi.js';
  import { createServer, saveServer, type MCPServer } from './serverApi.js';
  import { agentKeys } from '#lib/features/agents/queries.js';
  import MCPServerAuthorizationFields from './MCPServerAuthorizationFields.svelte';
  import MCPServerPricingFields from './MCPServerPricingFields.svelte';
  import { serverDraft, serverFields, transportLabels, validateServer, type ServerField } from './serverDraft.js';
  let {
    current,
    projects,
    onsaved,
    reload
  }: {
    current: MCPServer | null;
    projects: { id: string; name: string }[];
    reload?: () => void;
    onsaved: (server: MCPServer) => Promise<void>;
  } = $props();
  const initial = untrack(() => current);
  let baseline = $state.raw(initial);
  let draft = $state(serverDraft(initial));
  const access = useRole();
  const client = useQueryClient();
  const action = useMutation<ServerField>(() => client.invalidateQueries({ queryKey: agentKeys.servers() }));
  const canListExecutables = $derived(access.allows('GET /api/v1/mcp-executables'));
  const executables = createQuery(() => ({
    queryKey: agentKeys.mcpExecutables(),
    queryFn: ({ signal }) => listMCPExecutables(signal),
    enabled: !current && draft.transport === 'stdio' && canListExecutables,
    notifyOnChangeProps: 'all'
  }));
  const installedExecutables = $derived(executables.data?.enabled ? executables.data.items : []);
  const matchedExecutable = $derived(
    installedExecutables.find(
      (item) => item.name === draft.executable && item.digest.toLowerCase() === draft.digest.trim().toLowerCase()
    )?.name ?? ''
  );

  function selectInstalledExecutable(name: string) {
    const match = installedExecutables.find((item) => item.name === name);
    if (!match) return;
    draft.executable = match.name;
    draft.digest = match.digest;
  }

  async function save(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    const checked = validateServer($state.snapshot(draft), baseline);
    if (!action.check(checked)) return focusFormError(form);
    const accepted = await action.submit(
      { current: baseline, ...checked.value },
      (input, requestId) =>
        input.current ? saveServer(input.current, input.update, requestId) : createServer(input.create, requestId),
      async (server) => {
        baseline = server;
        draft = serverDraft(server);
        await onsaved(server);
      },
      { serverFields }
    );
    if (!accepted) await focusFormError(form);
  }
  export function isBusy() {
    return action.busy;
  }
  export function isDirty() {
    return hasChanges(serverDraft(baseline), $state.snapshot(draft));
  }
  registerFormDialogGuard({ dirty: isDirty, busy: () => action.busy });
  guardUnsavedChanges(() => isDirty() || action.busy, { includeSearch: true });
</script>

<form class="form-card" novalidate onsubmit={save}>
  <FormRequiredLegend />
  <fieldset disabled={action.busy}>
    <legend class="sr-only">Server settings</legend>
    <InputField label="Name" error={action.fieldErrors.name} required maxlength={100} bind:value={draft.name} />
    <SelectField
      label="Project"
      error={action.fieldErrors.project}
      required
      disabled={Boolean(current)}
      placeholder="Choose project"
      options={projects.map((item) => ({ value: item.id, label: item.name }))}
      bind:value={draft.project}
    />
    <SelectField
      label="Transport"
      error={action.fieldErrors.transport}
      disabled={Boolean(current)}
      options={transportLabels}
      bind:value={draft.transport}
    />
    {#if draft.transport === 'stdio'}
      {#if !current && installedExecutables.length > 0}
        <SelectField
          label="Installed executable"
          placeholder="Choose an installed executable or enter manually below"
          hint="Selecting an installed executable fills both Approved executable and Executable SHA256."
          options={installedExecutables.map((item) => ({
            value: item.name,
            label: `${item.name} (${shortDigest(item.digest)})`
          }))}
          value={matchedExecutable}
          onchange={(event) => selectInstalledExecutable(event.currentTarget.value)}
        />
      {/if}
      <InputField
        label="Approved executable"
        error={action.fieldErrors.executable}
        required
        disabled={Boolean(current)}
        bind:value={draft.executable}
      />
      <InputField
        label="Executable SHA256"
        error={action.fieldErrors.digest}
        required
        disabled={Boolean(current)}
        bind:value={draft.digest}
      />
    {:else}
      <InputField
        label="Endpoint"
        error={action.fieldErrors.endpoint}
        type="url"
        required
        bind:value={draft.endpoint}
      />
    {/if}
    <CheckField label="Enabled" bind:checked={draft.enabled} />
    {#if draft.transport !== 'stdio'}
      <InputField
        label="Bearer credential"
        error={action.fieldErrors.credential}
        type="password"
        autocomplete="new-password"
        bind:value={draft.credential}
        disabled={draft.removeCredential}
      />
      {#if baseline?.has_credential}<CheckField
          label="Remove stored bearer credential"
          bind:checked={draft.removeCredential}
        />{/if}
      <p class="inline-status">Leave secret fields blank to retain existing values</p>
    {/if}
    <MCPServerPricingFields
      bind:pricing={draft.pricing}
      tools={baseline?.catalog.tools ?? []}
      errors={action.fieldErrors}
    />
    {#if draft.transport !== 'stdio'}
      <MCPServerAuthorizationFields bind:draft errors={action.fieldErrors} />
    {/if}
  </fieldset>
  {#if reload && current?.etag !== baseline?.etag}
    <ConflictNotice notice="newer" onReload={reload} disabled={action.busy} />
  {/if}
  <FormErrorSummary message={action.error} />
  <FormActions sticky submit="Save and certify" busy={action.busy} />
</form>
