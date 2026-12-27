<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import { onDestroy } from 'svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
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
  let activeAction = $state<'password' | 'oidc' | ''>('');

  $effect(() => {
    if (!busy) activeAction = '';
  });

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
    activeAction = 'password';
    try {
      await onConfirm(password);
    } finally {
      password = '';
    }
  }

  async function verifyWithOidc() {
    if (!onOidc) return;
    activeAction = 'oidc';
    await onOidc();
  }

  function cancel() {
    if (!busy) onCancel();
  }
</script>

<FormDialog {title} {description} {busy} dirty={false} onClose={cancel}>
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
      <FormErrorSummary message={error} />
      <div class="form-actions">
        {#if onOidc}
          <Button
            variant="quiet"
            class="single-sign-on"
            busy={busy && activeAction === 'oidc'}
            disabled={busy}
            onclick={verifyWithOidc}
          >
            Verify with single sign-on
          </Button>
        {/if}
        <Button onclick={close} disabled={busy}>Cancel</Button>
        <Button variant="primary" busy={busy && activeAction !== 'oidc'} disabled={busy} type="submit">
          {busy && activeAction !== 'oidc' ? 'Verifying…' : 'Confirm'}
        </Button>
      </div>
    </form>
  {/snippet}
</FormDialog>

<style>
  .form-actions {
    justify-content: flex-end;
    margin-top: var(--space);
  }

  .form-actions :global(.single-sign-on) {
    margin-right: auto;
  }
</style>
