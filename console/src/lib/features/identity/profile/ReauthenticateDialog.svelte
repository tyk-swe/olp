<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import { onDestroy } from 'svelte';
  import Dialog from '#lib/components/Dialog.svelte';
  import InputField from '#lib/components/InputField.svelte';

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

<Dialog {title} {description} {busy} dismissOnBackdrop={false} canClose={() => !busy} onClose={cancel}>
  {#snippet children(close)}
    <form onsubmit={submit} novalidate>
      <InputField
        label="Current password"
        error={localError || undefined}
        type="password"
        autocomplete="current-password"
        bind:value={password}
        data-autofocus
        disabled={busy}
      />
      {#if error}<p class="inline-problem" role="alert">{error}</p>{/if}
      <div class="form-actions">
        {#if onOidc}
          <Button variant="quiet" class="single-sign-on" disabled={busy} onclick={onOidc}>
            Verify with single sign-on
          </Button>
        {/if}
        <Button onclick={close} disabled={busy}>Cancel</Button>
        <Button variant="primary" {busy} type="submit">
          {busy ? 'Verifying…' : 'Confirm'}
        </Button>
      </div>
    </form>
  {/snippet}
</Dialog>

<style>
  .form-actions {
    justify-content: flex-end;
    margin-top: var(--space);
  }

  .form-actions :global(.single-sign-on) {
    margin-right: auto;
  }
</style>
