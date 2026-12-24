<script lang="ts" generics="Input, Field extends string = never">
  import { onDestroy, type Snippet } from 'svelte';
  import Button from '#lib/components/Button.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { confirmDiscardChanges } from '#lib/editing/unsavedChanges.js';
  import type { FieldErrors, Validation } from '#lib/editing/validation.js';
  import { errorMessage } from '#lib/management/http.js';
  import { mutationError } from './presentation';

  let {
    title,
    allowed,
    validate,
    persist,
    onDraftChange,
    onBusyChange,
    onSaved,
    onCancel,
    referenceError = null,
    enrolling = false,
    saveBlocked = false,
    onEdit,
    submitLabel = 'Save',
    submittingLabel = 'Saving…',
    secondarySubmitLabel,
    persistSecondary,
    serverFields,
    confirmSubmit,
    children
  }: {
    title: string;
    allowed: boolean;
    validate: (mode: 'primary' | 'secondary') => Validation<Input, Field>;
    persist: (input: Input, requestId: string) => Promise<unknown>;
    onDraftChange: (dirty: boolean) => void;
    onBusyChange?: (busy: boolean) => void;
    onSaved: (result?: unknown) => Promise<void>;
    onCancel: () => void;
    referenceError?: unknown;
    enrolling?: boolean;
    saveBlocked?: boolean;
    onEdit?: () => void;
    submitLabel?: string;
    submittingLabel?: string;
    secondarySubmitLabel?: string;
    persistSecondary?: (input: Input, requestId: string) => Promise<unknown>;
    serverFields?: Readonly<Record<string, Field>>;
    confirmSubmit?: (input: Input, mode: 'primary' | 'secondary') => Promise<boolean>;
    children: Snippet<[{ fieldErrors: FieldErrors<Field>; busy: boolean; markDirty: () => void }]>;
  } = $props();

  const mutation = useMutation<Field>();
  let formElement = $state<HTMLFormElement>();
  let dirty = $state(false);
  const blocked = $derived(enrolling || saveBlocked);

  usePrincipalLifetime(() => {
    dirty = false;
  });

  $effect(() => onDraftChange(dirty || blocked || mutation.busy));
  $effect(() => onBusyChange?.(mutation.busy || enrolling));
  onDestroy(() => {
    onDraftChange(false);
    onBusyChange?.(false);
  });

  function markDirty() {
    dirty = true;
    onEdit?.();
  }

  async function cancel() {
    if ((dirty || blocked) && !(await confirmDiscardChanges(true))) return;
    onCancel();
  }

  function resolveInput(mode: 'primary' | 'secondary'): Input | undefined {
    const checked = validate(mode);
    if (mutation.check(checked)) return checked.value;
    if (formElement) void focusFormError(formElement);
    return undefined;
  }

  async function runSave(mode: 'primary' | 'secondary') {
    if (mutation.busy || blocked || !allowed) return;
    const input = resolveInput(mode);
    if (input === undefined) return;
    if (confirmSubmit && !(await confirmSubmit(input, mode))) return;
    const runner = mode === 'secondary' && persistSecondary ? persistSecondary : persist;
    const ok = await mutation.submit(
      input,
      runner,
      async (result) => {
        dirty = false;
        await onSaved(result);
      },
      {
        serverFields,
        failure: (cause, stage) => {
          if (stage === 'accept') {
            return `Changes saved, but the page could not update. ${errorMessage(cause)}`;
          }
          return mutationError(cause);
        }
      }
    );
    if (!ok && formElement) void focusFormError(formElement);
  }

  function save(event: SubmitEvent) {
    event.preventDefault();
    void runSave('primary');
  }
</script>

<div class="editor-shell stack" aria-label={`Code-mode ${title} editor`}>
  {#if referenceError}
    <p role="alert" class="inline-problem">
      Some choices could not be loaded. Existing selections are kept. Close and reopen to retry.
    </p>
  {/if}
  <form class="stack" bind:this={formElement} novalidate onsubmit={save} oninput={markDirty} onchange={markDirty}>
    <fieldset class="stack" disabled={mutation.busy || !allowed}>
      {@render children({ fieldErrors: mutation.fieldErrors, busy: mutation.busy, markDirty })}
    </fieldset>
    <div class="form-actions is-sticky">
      <FormErrorSummary flush message={mutation.error} />
      <Button
        type="submit"
        variant="primary"
        busy={mutation.busy && mutation.key !== 'secondary'}
        disabled={mutation.busy || blocked || !allowed}
      >
        {mutation.busy ? submittingLabel : submitLabel}
      </Button>
      {#if secondarySubmitLabel && persistSecondary}
        <Button
          disabled={mutation.busy || blocked || !allowed}
          busy={mutation.busy && mutation.key === 'secondary'}
          onclick={() => void runSave('secondary')}
        >
          {secondarySubmitLabel}
        </Button>
      {/if}
      <Button variant="quiet" disabled={mutation.busy || enrolling} onclick={cancel}>Cancel</Button>
    </div>
  </form>
</div>

<style>
  form :global(legend) {
    margin-bottom: 0.4rem;
    font-weight: 600;
  }

  .form-actions :global([data-error-summary]) {
    flex-basis: 100%;
  }
</style>
