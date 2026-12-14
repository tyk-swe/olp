<script lang="ts">
  import { useQueryClient } from '@tanstack/svelte-query';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { stateTitle } from '#lib/format.js';
  import { codeKeys } from '../api.js';
  import { activate, type Activation, type Result } from './api.js';
  import { modelIds, validateActivation, type ActivationDraft } from './drafts.js';

  let { id, status, disabled }: { id: string; status: Result['status']; disabled: boolean } = $props();
  const client = useQueryClient();
  const action = useMutation<keyof Activation>();
  const draft = $state<ActivationDraft>({ protocol: '', models: [], billing: '' });
  let activated = $state(false);
  const billingOptions = [
    { value: 'included', label: 'Included in my plan' },
    { value: 'metered', label: 'Metered usage' }
  ] as const;
  const options = $derived(
    [...new Set(status.models.map((model) => model.protocol))].map((value) => ({
      value,
      label: value === 'gemini' ? 'Google Gemini' : stateTitle(value)
    }))
  );
  const models = $derived(modelIds(status, draft.protocol));
  const errorId = $props.id();

  async function submit(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    if (activated || disabled || action.busy) return;
    const form = event.currentTarget;
    const checked = validateActivation(status, draft);
    if (!action.check(checked)) return focusFormError(form);
    const accepted = await action.submit(
      checked.value,
      (body, requestId) => activate(id, body, requestId),
      async () => {
        activated = true;
        notify('Account activated');
        await client.invalidateQueries({ queryKey: codeKeys.root });
      },
      { serverFields: { protocol: 'protocol', models: 'models', billing: 'billing' } }
    );
    if (!accepted) await focusFormError(form);
  }
</script>

<form class="stack" novalidate onsubmit={submit}>
  <fieldset class="stack" disabled={action.busy || disabled || activated}>
    <legend>Activate account</legend>
    <SelectField
      label="Protocol"
      placeholder="Choose protocol"
      {options}
      bind:value={draft.protocol}
      error={action.fieldErrors.protocol}
      onchange={() => {
        draft.models = [];
        draft.billing = '';
        action.dismiss();
      }}
    />
    {#if draft.protocol}
      <fieldset class="models">
        <legend>Models ({draft.models.length} selected, up to 100)</legend>
        {#each models as model (model)}
          <label class="check-field">
            <input
              type="checkbox"
              value={model}
              bind:group={draft.models}
              aria-invalid={action.fieldErrors.models ? 'true' : undefined}
              aria-describedby={action.fieldErrors.models ? errorId : undefined}
            />
            {model}
          </label>
        {/each}
      </fieldset>
      {#if action.fieldErrors.models}<p class="field-error" id={errorId}>{action.fieldErrors.models}</p>{/if}
    {/if}
    <SelectField
      label="Billing"
      required
      placeholder="Choose billing"
      options={billingOptions.filter((option) => draft.protocol !== 'gemini' || option.value === 'included')}
      bind:value={draft.billing}
      error={action.fieldErrors.billing}
      hint={draft.protocol === 'gemini'
        ? 'Choose included only if your plan covers every selected model. Publishing Google Gemini requires protocol translation.'
        : 'Choose included only if your plan covers every selected model. Metered usage requires an explicit paid target with a matching published price and credential slot.'}
    />
  </fieldset>
  <FormErrorSummary message={action.error} />
  <FormActions submit="Activate account" busyLabel="Activating…" busy={action.busy} disabled={disabled || activated} />
</form>

<style>
  .models {
    display: grid;
    gap: var(--space-tight);
    max-height: 16rem;
    overflow: auto;
  }
</style>
