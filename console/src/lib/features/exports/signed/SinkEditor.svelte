<script lang="ts">
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import { untrack } from 'svelte';
  import type { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { guardUnsavedChanges, hasChanges } from '#lib/editing/unsavedChanges.js';
  import ConflictNotice from '#lib/components/ConflictNotice.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormRequiredLegend from '#lib/components/FormRequiredLegend.svelte';
  import { FIELDS } from '#lib/copy/glossary.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { stateLabel } from '#lib/format.js';
  import { SIGNED_SINK_STREAMS } from '#lib/management/enums.js';
  import { saveSink, type Sink } from './api';
  import { sinkDraft, sinkServerFields, validateSink, type SinkField } from './sinkDraft';
  let {
    action,
    current,
    projects,
    saved,
    reload,
    cancel
  }: {
    action: ReturnType<typeof useMutation<SinkField>>;
    current: Sink | null;
    projects: { id: string; name: string }[];
    reload?: () => void;
    cancel?: () => void;
    saved: (value: Sink) => Promise<void>;
  } = $props();
  const id = $props.id();
  const streamsErrorId = `${id}-streams-error`;
  const initial = untrack(() => current);
  let baseline = $state.raw(initial);
  let draft = $state(sinkDraft(initial));
  const access = useRole();
  const canInstallScope = $derived(access.allows('PUT /api/v1/settings/{key}'));
  async function submit(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    const checked = validateSink($state.snapshot(draft), !baseline && !canInstallScope);
    if (!action.check(checked)) return focusFormError(form);
    const accepted = await action.submit(
      { current: baseline, body: checked.value },
      (input, requestId) => saveSink(input.current, input.body, requestId),
      async (value) => {
        baseline = value;
        draft = sinkDraft(value);
        await saved(value);
      },
      { serverFields: sinkServerFields }
    );
    if (!accepted) await focusFormError(form);
  }
  export function isDirty() {
    return hasChanges(sinkDraft(baseline), $state.snapshot(draft));
  }
  guardUnsavedChanges(isDirty);
</script>

<form class="form-card" novalidate onsubmit={submit}>
  <FormRequiredLegend />
  <fieldset disabled={action.busy}>
    <InputField label="Name" error={action.fieldErrors.name} required bind:value={draft.name} />
    <SelectField
      label="Scope"
      error={action.fieldErrors.project}
      required={!canInstallScope}
      disabled={Boolean(current)}
      bind:value={draft.project}
      placeholder={canInstallScope ? 'Installation' : 'Choose project'}
      options={projects.map((item) => ({ value: item.id, label: item.name }))}
    />
    <InputField
      label="HTTP or HTTPS destination"
      error={action.fieldErrors.destination}
      type="url"
      required
      bind:value={draft.destination}
    />
    <fieldset class="form-field full">
      <legend>{FIELDS.signedRecordStreams.label}</legend>
      {#each SIGNED_SINK_STREAMS as stream (stream)}<label class="check-field">
          <input
            type="checkbox"
            value={stream}
            bind:group={draft.streams}
            disabled={stream === 'audit' && Boolean(draft.project) && !draft.streams.includes('audit')}
            aria-invalid={action.fieldErrors.streams ? 'true' : undefined}
            aria-describedby={action.fieldErrors.streams ? streamsErrorId : undefined}
          />{stateLabel(stream)}
        </label>{/each}
      <FieldError id={streamsErrorId} message={action.fieldErrors.streams} />
    </fieldset>
    <InputField
      label="Replacement signing credential"
      error={action.fieldErrors.credential}
      type="password"
      autocomplete="new-password"
      bind:value={draft.credential}
      disabled={draft.removeCredential}
    />
    <p class="inline-status">
      Blank retains the current credential. {baseline?.has_credential
        ? 'A signing credential is configured'
        : 'No signing credential is configured'}
    </p>
    {#if baseline?.has_credential}<CheckField
        label="Remove signing credential"
        bind:checked={draft.removeCredential}
      />{/if}
    <CheckField label="Enabled" bind:checked={draft.enabled} />
  </fieldset>
  {#if reload && current?.etag !== baseline?.etag}
    <ConflictNotice notice="newer" onReload={reload} disabled={action.busy} />
  {/if}
  <FormErrorSummary message={action.error} />
  <FormActions sticky submit="Save export" busy={action.busy} onCancel={cancel} />
</form>
