<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import Dialog from '#lib/components/Dialog.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { errorMessage } from '#lib/management/http.js';
  import { GUARDRAIL_TYPES } from '#lib/management/enums.js';
  import type { Definition } from '#lib/domain/guardrails/api.js';
  import CredentialsPanel from './CredentialsPanel.svelte';
  import { activateDefinition, saveDefinition as saveDefinitionAPI, type Credential } from './api';
  import {
    definitionServerFields,
    externalDefinition,
    validateDefinition,
    type DefinitionDraft,
    type DefinitionField
  } from './definitionDraft';

  let {
    refresh,
    definitionEditor,
    selected = $bindable(),
    projects,
    credentials,
    draft = $bindable(),
    onClose
  }: {
    refresh: (current: () => boolean) => Promise<void>;
    definitionEditor: number;
    selected: Definition | null;
    projects: readonly { id: string; name: string }[];
    credentials: Credential[];
    draft: DefinitionDraft;
    onClose: () => void;
  } = $props();

  const id = $props.id();
  const egressErrorId = `${id}-egress-error`;
  const saveMutation = useMutation<DefinitionField>();
  const activateMutation = useMutation();
  const busy = $derived(saveMutation.busy || activateMutation.busy);
  const error = $derived(saveMutation.error || activateMutation.error);
  const external = $derived(externalDefinition(draft.type));
  const typeOptions = GUARDRAIL_TYPES.map((value) => ({ value, label: value }));
  const credentialOptions = $derived(
    credentials
      .filter((item) => item.project_id === draft.project)
      .map((item) => ({ value: item.id, label: item.name }))
  );
  const onErrorOptions = [
    { value: 'fail_closed', label: 'Block the request' },
    { value: 'fail_open', label: 'Continue and record the failure' }
  ] as const;

  async function saveDefinition(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    if (busy) return;
    activateMutation.dismiss();
    const form = event.currentTarget;
    const input = $state.snapshot(draft);
    const checked = validateDefinition(input);
    if (!saveMutation.check(checked)) return focusFormError(form);
    const editor = definitionEditor;
    const accepted = await saveMutation.submit(
      {
        selected,
        project: input.project,
        type: input.type,
        body: {
          name: input.name,
          configuration: {
            ...checked.value,
            ...(externalDefinition(input.type)
              ? { content_egress: input.egress, ...(input.credentialID ? { credential_ref: input.credentialID } : {}) }
              : {})
          },
          timeout_ms: input.timeout,
          on_error: input.onError
        }
      },
      (value, requestId) => saveDefinitionAPI(value.selected, value.project, value.type, value.body, requestId),
      async (saved, current) => {
        if (!current()) return;
        if (editor === definitionEditor) {
          selected = saved;
          notify('Draft saved. Activate it when it is ready');
        }
        await refresh(current);
      },
      { key: 'definition', serverFields: definitionServerFields, failure: (cause) => errorMessage(cause) }
    );
    if (!accepted) await focusFormError(form);
  }

  async function activateDefinitionRevision() {
    const definition = selected;
    if (!definition || busy) return;
    saveMutation.dismiss();
    await activateMutation.submit(
      definition,
      (input, requestId) => activateDefinition(input, requestId),
      async (_, current) => {
        if (!current()) return;
        notify('Check activated');
        onClose();
        await refresh(current);
      },
      { key: 'activate', failure: (cause) => errorMessage(cause) }
    );
  }
</script>

<Dialog
  title={selected ? selected.name : 'New check'}
  description={selected ? `Revision ${selected.revision}. Saving creates a new draft revision.` : undefined}
  placement="side"
  size="wide"
  {onClose}
>
  <form class="form-grid" onsubmit={saveDefinition}>
    <InputField
      full
      label="Name"
      error={saveMutation.fieldErrors.name}
      required
      maxlength={100}
      bind:value={draft.name}
    />
    <SelectField
      label="Project"
      error={saveMutation.fieldErrors.project}
      required
      disabled={!!selected}
      placeholder="Choose a project"
      options={projects.map((value) => ({ value: value.id, label: value.name }))}
      bind:value={draft.project}
    />
    <SelectField label="Type" options={typeOptions} disabled={!!selected} bind:value={draft.type} />
    <TextareaField
      full
      label="Configuration (JSON)"
      class="mono"
      required
      rows={8}
      spellcheck="false"
      bind:value={draft.configuration}
    />
    {#if external}
      <SelectField
        full
        label="Credential"
        placeholder="Use configuration reference"
        options={credentialOptions}
        bind:value={draft.credentialID}
      />
      <div class="replacement">
        <Button
          disabled={!draft.project}
          aria-expanded={draft.creatingCredential}
          onclick={() => {
            draft.creatingCredential = !draft.creatingCredential;
          }}
        >
          Create replacement credential
        </Button>
      </div>
      <div class="full">
        <CheckField
          required
          aria-invalid={saveMutation.fieldErrors.egress ? 'true' : undefined}
          aria-describedby={saveMutation.fieldErrors.egress ? egressErrorId : undefined}
          bind:checked={draft.egress}
        >
          I acknowledge that this guardrail sends inspected content to its configured endpoint.
        </CheckField>
        {#if saveMutation.fieldErrors.egress}<p class="field-error" id={egressErrorId}>
            {saveMutation.fieldErrors.egress}
          </p>{/if}
      </div>
    {/if}
    <InputField
      label="Timeout (milliseconds)"
      error={saveMutation.fieldErrors.timeout}
      type="number"
      min={1}
      max={300000}
      required
      bind:value={draft.timeout}
    />
    <SelectField label="On evaluation error" options={onErrorOptions} bind:value={draft.onError} />
    <FormErrorSummary full message={error} />
    <FormActions sticky submit="Save draft" busy={saveMutation.busy} disabled={busy}>
      {#if selected}<Button busy={activateMutation.busy} disabled={busy} onclick={activateDefinitionRevision}>
          Activate revision {selected.revision}
        </Button>{/if}
    </FormActions>
  </form>
  {#if draft.creatingCredential}<CredentialsPanel
      {projects}
      projectID={draft.project}
      oncreated={(id) => {
        draft.credentialID = id;
        draft.creatingCredential = false;
      }}
    />{/if}
</Dialog>

<style>
  .replacement,
  .full {
    grid-column: 1 / -1;
  }

  .replacement {
    justify-self: start;
  }

  form > :global(.form-actions) {
    grid-column: 1 / -1;
  }
</style>
