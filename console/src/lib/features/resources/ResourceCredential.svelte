<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import { resourceSessionKey as sessionKey } from './sessionKey.svelte.js';
  let { busy, onChange }: { busy: boolean; onChange: () => void } = $props();
  let input = $state<HTMLInputElement>();
</script>

<div class="credential-strip">
  <div class="credential-header">
    <span class="credential-caption">
      {#if sessionKey.value.trim()}
        <span class="saved-tag">Saved for session</span>
      {:else}
        Kept in memory for this session only
      {/if}
    </span>
    {#if sessionKey.value}
      <Button
        variant="quiet"
        small
        disabled={busy}
        onclick={() => {
          sessionKey.clear();
          onChange();
          input?.focus();
        }}
      >
        Clear
      </Button>
    {/if}
  </div>
  <InputField
    label="Inference API key"
    type="password"
    autocomplete="off"
    placeholder="olp_…"
    bind:inputEl={input}
    bind:value={sessionKey.value}
    oninput={onChange}
    disabled={busy}
  />
</div>

<style>
  .credential-strip {
    display: grid;
    gap: var(--space-tight);
    padding: var(--space);
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
    background: var(--surface-subtle);
  }

  .credential-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-tight);
    font-size: var(--text-caption);
  }

  .credential-caption {
    color: var(--foreground-muted);
  }

  .saved-tag {
    color: var(--success);
    font-weight: 500;
  }
</style>
