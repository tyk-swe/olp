<script lang="ts">
  import { useQueryClient } from '@tanstack/svelte-query';
  import { untrack } from 'svelte';
  import InputField from '#lib/components/InputField.svelte';
  import FilterStatus from '#lib/components/FilterStatus.svelte';
  import Button from '#lib/components/Button.svelte';
  import FormRequiredLegend from '#lib/components/FormRequiredLegend.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { protocolLabels } from '../presentation.js';
  import { codeKeys } from '../api.js';
  import { activate, type Activation, type Result } from './api.js';
  import { modelIds, validateActivation, type ActivationDraft } from './drafts.js';

  let {
    id,
    status,
    disabled,
    onActivated,
    busy = $bindable(false)
  }: {
    onActivated?: (id: string) => void;
    busy?: boolean;
    id: string;
    status: Result['status'];
    disabled: boolean;
  } = $props();
  const client = useQueryClient();
  const action = useMutation<keyof Activation>();
  let term = $state('');
  $effect(() => {
    busy = action.busy;
  });
  let activated = $state(false);
  const billingOptions: Record<Activation['billing'], string> = {
    included: 'Included in my plan',
    metered: 'Metered usage'
  };
  const billingChoices = $derived(
    Object.entries(billingOptions)
      .filter(([value]) => draft.protocol !== 'gemini' || value === 'included')
      .map(([value, label]) => ({ value, label }))
  );
  const options = $derived(
    [...new Set(status.models.map((model) => model.protocol))].map((value) => ({ value, label: protocolLabels[value] }))
  );
  const draft = $state<ActivationDraft>(
    untrack(() => ({
      protocol: onActivated && options.length === 1 ? options[0].value : '',
      models: [],
      billing: onActivated ? 'included' : ''
    }))
  );
  const models = $derived(modelIds(status, draft.protocol));
  const matches = $derived(models.filter((model) => model.toLowerCase().includes(term.trim().toLowerCase())));
  const selection = $derived([...new Set([...draft.models, ...matches])]);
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
      async ({ id }) => {
        activated = true;
        notify('Account activated');
        onActivated?.(id);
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
    <FormRequiredLegend />
    <SelectField
      label="Protocol"
      placeholder="Choose protocol"
      {options}
      bind:value={draft.protocol}
      error={action.fieldErrors.protocol}
      onchange={() => {
        draft.models = [];
        term = '';
        draft.billing = onActivated ? 'included' : '';
        action.dismiss();
      }}
    />
    {#if draft.protocol}
      <InputField label="Search models" type="search" bind:value={term} />
      <FilterStatus
        count={matches.length}
        filtering={Boolean(term.trim())}
        filterKey={`${draft.protocol}:${term.trim()}`}
        itemLabel={['model', 'models']}
      />
      <div class="page-actions">
        <Button
          small
          disabled={!matches.length || selection.length > 100}
          onclick={() => {
            draft.models = selection;
          }}
        >
          Select all
        </Button>
        <Button
          small
          disabled={!draft.models.length}
          onclick={() => {
            draft.models = [];
          }}
        >
          Clear selection
        </Button>
      </div>
      <fieldset class="scroll-choices">
        <legend>Models ({draft.models.length} selected, up to 100)</legend>
        {#each matches as model (`${draft.protocol}:${model}`)}
          <label class="check-field">
            <input
              type="checkbox"
              value={model}
              checked={draft.models.includes(model)}
              onchange={(event) => {
                draft.models = event.currentTarget.checked
                  ? [...draft.models, model]
                  : draft.models.filter((id) => id !== model);
              }}
              aria-invalid={action.fieldErrors.models ? 'true' : undefined}
              aria-describedby={action.fieldErrors.models ? errorId : undefined}
            />
            {model}
          </label>
        {/each}
      </fieldset>
      <FieldError id={errorId} message={action.fieldErrors.models} />
    {/if}
    {#if onActivated}<p>Billing · Included in my plan. Only select models covered by your subscription.</p>{:else}
      <SelectField
        label="Billing"
        required
        placeholder="Choose billing"
        options={billingChoices}
        bind:value={draft.billing}
        error={action.fieldErrors.billing}
        hint={draft.protocol === 'gemini'
          ? 'Choose Included only if all models are covered. Enable translation to publish Gemini.'
          : 'Choose Included only if all models are covered. Metered needs a paid target with a published price and matching slot.'}
      />
    {/if}
  </fieldset>
  <FormErrorSummary message={action.error} />
  <FormActions submit="Activate account" busyLabel="Activating…" busy={action.busy} disabled={disabled || activated} />
</form>
