<script lang="ts" generics="Input, Field extends string = never">
  import { onDestroy, type Snippet } from 'svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { confirmDiscardChanges } from '#lib/editing/unsavedChanges.js';
  import type { FieldErrors, Validation } from '#lib/editing/validation.js';
  import {
    ApiProblem,
    errorMessage,
    unanswered
  } from '#lib/management/http.js';
  import { mutationError } from './presentation';

  let {
    title,
    creating,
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
    lockFields = false,
    submitLabel = 'Save',
    submittingLabel = 'Saving…',
    secondarySubmitLabel,
    persistSecondary,
    confirmSubmit,
    children
  }: {
    title: string;
    creating: boolean;
    allowed: boolean;
    validate: () => Validation<Input, Field>;
    persist: (input: Input, requestId: string) => Promise<unknown>;
    onDraftChange: (dirty: boolean) => void;
    onBusyChange?: (busy: boolean) => void;
    onSaved: (result?: unknown) => Promise<void>;
    onCancel: () => void;
    referenceError?: unknown;
    enrolling?: boolean;
    saveBlocked?: boolean;
    lockFields?: boolean;
    submitLabel?: string;
    submittingLabel?: string;
    secondarySubmitLabel?: string;
    persistSecondary?: (input: Input, requestId: string) => Promise<unknown>;
    confirmSubmit?: (
      input: Input,
      mode: 'primary' | 'secondary'
    ) => Promise<boolean>;
    children: Snippet<
      [
        {
          fieldErrors: FieldErrors<Field>;
          locked: boolean;
          markDirty: () => void;
        }
      ]
    >;
  } = $props();

  const mutation = useMutation<Field>();
  let formElement = $state<HTMLFormElement>();
  let dirty = $state(false);
  let locked = $state.raw<Input>();
  let lockedMode = $state<'primary' | 'secondary'>('primary');
  const blocked = $derived(enrolling || saveBlocked);
  const submitted = $derived(locked !== undefined);

  const capture = usePrincipalLifetime(() => {
    dirty = false;
    locked = undefined;
  });

  $effect(() =>
    onDraftChange(dirty || submitted || blocked || lockFields || mutation.busy)
  );
  $effect(() => onBusyChange?.(mutation.busy || enrolling));
  onDestroy(() => {
    onDraftChange(false);
    onBusyChange?.(false);
  });

  function markDirty() {
    dirty = true;
  }

  function cancel() {
    if (confirmDiscardChanges(dirty || submitted || blocked || lockFields))
      onCancel();
  }

  async function editRequest() {
    const current = capture();
    if (
      !(await confirmAction({
        title: 'Start a new request?',
        body: 'The last request may already have been saved. Check before submitting again.',
        confirmLabel: 'Start over'
      })) ||
      !current()
    )
      return;
    locked = undefined;
    mutation.reset();
  }

  function resolveInput(): Input | undefined {
    if (locked !== undefined) return locked;
    const checked = validate();
    if (mutation.check(checked)) return checked.value;
    if (formElement) void focusFormError(formElement);
    return undefined;
  }

  async function runSave(mode: 'primary' | 'secondary') {
    if (mutation.busy || blocked || !allowed) return;
    const input = resolveInput();
    if (input === undefined) return;
    const activeMode = submitted ? lockedMode : mode;
    if (confirmSubmit && !(await confirmSubmit(input, activeMode))) return;
    const runner =
      activeMode === 'secondary' && persistSecondary
        ? persistSecondary
        : persist;
    const ok = await mutation.submit(
      input,
      runner,
      async (result) => {
        dirty = false;
        locked = undefined;
        await onSaved(result);
      },
      {
        failure: (cause, stage) => {
          if (stage === 'accept') {
            return `Changes saved, but the page could not update. ${errorMessage(cause)}`;
          }
          if (
            creating &&
            (unanswered(cause) || !(cause instanceof ApiProblem))
          ) {
            locked = input;
            lockedMode = activeMode;
          } else {
            locked = undefined;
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

<div class="editor-shell" aria-label={`Code-mode ${title} editor`}>
  {#if referenceError}
    <p role="alert" class="inline-problem">
      Some choices could not be loaded. Existing selections are kept. Close and
      reopen to retry.
    </p>
  {/if}
  <form
    bind:this={formElement}
    novalidate
    onsubmit={save}
    oninput={markDirty}
    onchange={markDirty}
  >
    <fieldset disabled={mutation.busy || submitted || lockFields || !allowed}>
      {@render children({
        fieldErrors: mutation.fieldErrors,
        locked: mutation.busy || submitted || lockFields,
        markDirty
      })}
    </fieldset>
    <div class="form-actions is-sticky">
      {#if mutation.error}
        <p role="alert" class="field-error" tabindex="-1" data-error-summary>
          {mutation.error}
        </p>
      {/if}
      <button
        class="button button-primary"
        type="submit"
        aria-busy={mutation.busy}
        disabled={mutation.busy || blocked || !allowed}
      >
        {mutation.busy
          ? submittingLabel
          : submitted
            ? 'Retry save'
            : submitLabel}
      </button>
      {#if secondarySubmitLabel && persistSecondary && !submitted}
        <button
          class="button button-secondary"
          type="button"
          disabled={mutation.busy || blocked || !allowed}
          onclick={() => void runSave('secondary')}
        >
          {secondarySubmitLabel}
        </button>
      {/if}
      <button
        class="button button-quiet"
        type="button"
        disabled={mutation.busy || enrolling}
        onclick={cancel}
      >
        Cancel
      </button>
      {#if submitted}
        <button
          class="button button-quiet"
          type="button"
          disabled={mutation.busy || !allowed}
          onclick={editRequest}
        >
          Edit request
        </button>
        <p class="inline-status">
          Retry keeps the original submission to recover a lost response.
        </p>
      {/if}
    </div>
  </form>
</div>

<style>
  .editor-shell {
    display: grid;
    gap: var(--space);
  }

  form,
  form :global(fieldset) {
    display: grid;
    gap: var(--space);
  }

  form :global(fieldset) {
    min-width: 0;
    padding: 0;
    margin: 0;
  }

  form :global(legend) {
    margin-bottom: 0.4rem;
    font-weight: 600;
  }

  .field-error {
    flex-basis: 100%;
  }
</style>
