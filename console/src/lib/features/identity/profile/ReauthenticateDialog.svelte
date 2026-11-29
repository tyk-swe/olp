<script lang="ts">
  import { onDestroy } from 'svelte';
  import Dialog from '#lib/components/Dialog.svelte';
  import FormField from '#lib/components/FormField.svelte';

  let {
    title = 'Confirm your identity',
    description,
    busy = false,
    error = '',
    onConfirm,
    onOidc,
    onCancel
  }: {
    title?: string;
    description: string;
    busy?: boolean;
    error?: string;
    onOidc?: () => void | Promise<void>;
    onConfirm: (password: string) => void | Promise<void>;
    onCancel: () => void;
  } = $props();

  let password = $state('');
  let localError = $state('');

  onDestroy(() => {
    password = '';
  });

  async function submit(event: SubmitEvent) {
    event.preventDefault();
    if (!password) {
      localError = 'Enter your current password.';
      return;
    }
    localError = '';
    await onConfirm(password);
    password = '';
  }

  function cancel() {
    if (!busy) onCancel();
  }
</script>

<Dialog
  {title}
  {description}
  {busy}
  dismissOnBackdrop={false}
  canClose={() => !busy}
  onClose={cancel}
>
  {#snippet children(close)}
    <form onsubmit={submit} novalidate>
      <FormField label="Current password" error={localError || undefined}>
        {#snippet control(attributes)}
          <input
            {...attributes}
            type="password"
            autocomplete="current-password"
            bind:value={password}
            data-autofocus
            disabled={busy}
          />
        {/snippet}
      </FormField>
      {#if error}<p class="inline-problem" role="alert">{error}</p>{/if}
      <div class="form-actions">
        {#if onOidc}
          <button
            class="button button-quiet single-sign-on"
            type="button"
            disabled={busy}
            onclick={onOidc}
          >
            Verify with single sign-on
          </button>
        {/if}
        <button
          class="button button-secondary"
          type="button"
          onclick={close}
          disabled={busy}
        >
          Cancel
        </button>
        <button
          class="button button-primary"
          type="submit"
          disabled={busy}
          aria-busy={busy}
        >
          {busy ? 'Verifying…' : 'Confirm'}
        </button>
      </div>
    </form>
  {/snippet}
</Dialog>

<style>
  .form-actions {
    justify-content: flex-end;
    margin-top: var(--space);
  }

  .single-sign-on {
    margin-right: auto;
  }
</style>
