<script lang="ts">
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import FormRequiredLegend from '#lib/components/FormRequiredLegend.svelte';
  import { untrack } from 'svelte';
  import { useQueryClient } from '@tanstack/svelte-query';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { guardUnsavedChanges, hasChanges } from '#lib/editing/unsavedChanges.js';
  import ConflictNotice from '#lib/components/ConflictNotice.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import { registerFormDialogGuard } from '#lib/components/FormDialog.svelte';
  import InputField from '#lib/components/InputField.svelte';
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
  const client = useQueryClient();
  const action = useMutation<ServerField>(() => client.invalidateQueries({ queryKey: agentKeys.servers() }));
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
  export function isDirty() {
    return hasChanges(serverDraft(baseline), $state.snapshot(draft));
  }
  registerFormDialogGuard({ dirty: isDirty, busy: () => action.busy });
  guardUnsavedChanges(isDirty);
</script>

<form class="form-card" novalidate onsubmit={save}>
  <FormRequiredLegend />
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
    <InputField label="Endpoint" error={action.fieldErrors.endpoint} type="url" required bind:value={draft.endpoint} />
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
  {#if reload && current?.etag !== baseline?.etag}
    <ConflictNotice notice="newer" onReload={reload} disabled={action.busy} />
  {/if}
  <FormErrorSummary message={action.error} />
  <FormActions sticky submit="Save and certify" busy={action.busy} />
</form>
