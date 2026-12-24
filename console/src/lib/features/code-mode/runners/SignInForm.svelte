<script lang="ts">
  import { untrack } from 'svelte';
  import Button from '#lib/components/Button.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import type { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import type { Command, Result } from './api.js';
  import { approvalURL, signInMethods, validateLogin, type LoginField } from './drafts.js';

  let {
    status,
    pending,
    action,
    send
  }: {
    status: Result['status'];
    pending: Result | undefined;
    action: ReturnType<typeof useMutation<LoginField>>;
    send: (body: Command) => Promise<boolean>;
  } = $props();
  const methods = $derived(signInMethods(status));
  let input = $state(untrack(() => (!pending && methods.length === 1 ? methods[0].value : '')));

  async function login(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    if (action.busy) return;
    const checked = validateLogin(status, pending, input);
    if (!action.check(checked)) return focusFormError(form);
    if (pending?.prompt && pending.prompt.type !== 'select') input = '';
    if (!(await send(checked.value))) await focusFormError(form);
  }
</script>

<form class="stack" novalidate onsubmit={login} autocomplete="off">
  <fieldset disabled={action.busy}>
    {#if pending?.prompt}
      {@const prompt = pending.prompt}
      {#if prompt.type === 'select'}
        <SelectField
          label={prompt.message}
          placeholder="Choose an option"
          options={prompt.options ?? []}
          bind:value={input}
          error={action.fieldErrors.answer}
        />
      {:else if prompt.type === 'confirm'}
        <p>{prompt.message}</p>
      {:else}
        <InputField
          label={prompt.message}
          type="password"
          autocomplete="new-password"
          placeholder={prompt.placeholder}
          bind:value={input}
          error={action.fieldErrors.answer}
        />
      {/if}
    {:else if methods.length}
      <SelectField
        label="Sign-in method"
        placeholder="Choose a method"
        options={methods}
        bind:value={input}
        error={action.fieldErrors.method}
      />
    {:else}
      <p>No sign-in methods available. Refresh discovery to try again.</p>
    {/if}
  </fieldset>
  <FormErrorSummary message={action.error} />
  <FormActions
    submit={pending ? (pending.prompt?.type === 'confirm' ? 'Confirm sign-in' : 'Continue') : 'Sign in'}
    disabled={action.busy ||
      (pending
        ? !pending.prompt || !pending.step || Boolean(pending.url && !approvalURL(pending.url))
        : !methods.length)}
    busy={action.busy && action.key !== 'cancel'}
  >
    <Button
      disabled={action.busy}
      busy={action.key === 'cancel'}
      onclick={() => send({ kind: 'cancel', step: pending?.step })}
    >
      {pending ? 'Cancel sign-in' : 'Clear pending sign-in'}
    </Button>
  </FormActions>
</form>
