<script lang="ts">
  import Button from './Button.svelte';
  import type { ConflictNoticeKind } from '#lib/editing/concurrentEdit.js';

  let {
    notice,
    onReload,
    onOverwrite,
    disabled = false
  }: {
    notice: ConflictNoticeKind;
    onReload: () => void | Promise<void>;
    onOverwrite?: () => void | Promise<void>;
    disabled?: boolean;
  } = $props();
</script>

{#if notice}
  <div
    class:conflict={notice === 'conflict'}
    class="concurrent-notice"
    role={notice === 'conflict' ? 'alert' : 'status'}
  >
    <div>
      <strong>
        {notice === 'conflict' ? 'This item changed elsewhere.' : 'A newer version is available.'}
      </strong>
      <span>
        {onOverwrite
          ? 'Saving anyway replaces the newer version.'
          : notice === 'conflict'
            ? 'Reload the latest version before saving again.'
            : 'Your unsaved changes have not been overwritten.'}
      </span>
      <small>Reloading discards your unsaved changes.</small>
    </div>
    {#if onOverwrite}<Button small onclick={onOverwrite} {disabled}>Save anyway</Button>{/if}
    <Button small onclick={onReload} {disabled}>Reload</Button>
  </div>
{/if}

<style>
  .concurrent-notice {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 1rem;
    margin: 1rem 0;
    padding: 0.75rem 1rem;
    border-radius: var(--radius-card);
    background: var(--warning-soft);
    color: var(--warning);
  }
  .concurrent-notice.conflict {
    background: var(--danger-soft);
    color: var(--danger);
  }
  .concurrent-notice div {
    display: grid;
    gap: 0.15rem;
  }
  .concurrent-notice span,
  .concurrent-notice small {
    color: var(--foreground);
    font-size: var(--text-control-sm);
  }
  @media (forced-colors: active) {
    .concurrent-notice {
      border: 1px solid CanvasText;
    }
  }
  @media (max-width: 36rem) {
    .concurrent-notice {
      align-items: stretch;
      flex-direction: column;
    }
  }
</style>
