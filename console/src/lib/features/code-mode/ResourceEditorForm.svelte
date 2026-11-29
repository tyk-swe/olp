<script lang="ts" generics="Input">
  import { onDestroy, type Snippet } from 'svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { confirmDiscardChanges } from '#lib/editing/unsavedChanges.js';
  import type { Validation } from '#lib/editing/validation.js';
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
    onSaved,
    onCancel,
    referenceError = null,
    enrolling = false,
    saveBlocked = false,
    children,
    enrollment
  }: {
    title: string;
    creating: boolean;
    allowed: boolean;
    validate: () => Validation<Input, never>;
    persist: (input: Input, requestId: string) => Promise<unknown>;
    onDraftChange: (dirty: boolean) => void;
    onSaved: () => Promise<void>;
    onCancel: () => void;
    referenceError?: unknown;
    enrolling?: boolean;
    saveBlocked?: boolean;
    children: Snippet;
    enrollment?: Snippet<[{ locked: boolean; markDirty: () => void }]>;
  } = $props();

  const mutation = useMutation();
  let dirty = $state(false);
  let locked = $state.raw<Input>();
  const blocked = $derived(enrolling || saveBlocked);
  const submitted = $derived(locked !== undefined);

  const capture = usePrincipalLifetime(() => {
    dirty = false;
    locked = undefined;
  });

  $effect(() => onDraftChange(dirty || submitted || blocked || mutation.busy));
  onDestroy(() => onDraftChange(false));

  function markDirty() {
    dirty = true;
  }

  function cancel() {
    if (confirmDiscardChanges(dirty || submitted || blocked)) onCancel();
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
    return mutation.check(checked) ? checked.value : undefined;
  }

  async function save(event: SubmitEvent) {
    event.preventDefault();
    if (mutation.busy || blocked || !allowed) return;
    const input = resolveInput();
    if (input === undefined) return;
    await mutation.submit(
      input,
      persist,
      async () => {
        dirty = false;
        locked = undefined;
        await onSaved();
      },
      {
        failure: (cause, stage) => {
          if (stage === 'accept') {
            return `Changes saved, but the page could not update. ${errorMessage(cause)}`;
          }
          locked =
            creating && (unanswered(cause) || !(cause instanceof ApiProblem))
              ? input
              : undefined;
          return mutationError(cause);
        }
      }
    );
  }
</script>

{#snippet actions()}
  <div class="form-actions is-sticky">
    {#if mutation.error}<p role="alert" class="field-error">
        {mutation.error}
      </p>{/if}
    <button
      class="button button-primary"
      type="submit"
      aria-busy={mutation.busy}
      disabled={mutation.busy || blocked || !allowed}
    >
      {mutation.busy ? 'Saving…' : submitted ? 'Retry save' : 'Save'}
    </button>
    <button
      class="button button-secondary"
      type="button"
      disabled={mutation.busy || enrolling}
      onclick={cancel}
    >
      Cancel
    </button>
    {#if submitted}<button
        class="button button-quiet"
        type="button"
        disabled={mutation.busy || !allowed}
        onclick={editRequest}
      >
        Edit request
      </button>
      <p class="inline-status">
        Retry keeps the original submission to recover a lost response.
      </p>{/if}
  </div>
{/snippet}

<section class="card stack-card" aria-label="Code-mode editor">
  <h2>{creating ? 'Create' : 'Edit'} {title}</h2>
  {#if referenceError}<p role="alert" class="inline-problem">
      Some choices could not be loaded. Existing selections are retained. Cancel
      and reopen to retry.
    </p>{/if}
  <form onsubmit={save} oninput={markDirty} onchange={markDirty}>
    <fieldset disabled={mutation.busy || submitted || !allowed}>
      {@render children()}
    </fieldset>
    {@render actions()}
  </form>
  {@render enrollment?.({ locked: mutation.busy || submitted, markDirty })}
</section>

<style>
  section {
    margin-top: 0;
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
    margin-bottom: 0.5rem;
    font-weight: 600;
  }
  .field-error {
    flex-basis: 100%;
  }
</style>
