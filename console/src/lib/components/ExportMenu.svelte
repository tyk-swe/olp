<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Menu from '#lib/components/Menu.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';

  let {
    label = 'Export',
    small = false,
    busy = false,
    disabled = false,
    hasUnappliedChanges = false,
    onExportCsv,
    onExportJsonl,
    onApplyFilters,
    onApplyAndExportCsv,
    onApplyAndExportJsonl
  }: {
    label?: string;
    small?: boolean;
    busy?: boolean;
    disabled?: boolean;
    hasUnappliedChanges?: boolean;
    onExportCsv: () => void;
    onExportJsonl?: () => void;
    onApplyFilters?: () => void;
    onApplyAndExportCsv?: () => void;
    onApplyAndExportJsonl?: () => void;
  } = $props();
</script>

<Menu {label}>
  {#snippet trigger({ id, popovertarget })}
    <Button
      {id}
      {popovertarget}
      variant="secondary"
      {small}
      {busy}
      {disabled}
      class={['export-trigger', hasUnappliedChanges && 'has-unapplied']}
    >
      {#if hasUnappliedChanges}
        <span class="export-dirty-dot" aria-hidden="true"></span>
      {/if}
      <span>{busy ? 'Exporting…' : label}</span>
      {#if hasUnappliedChanges}
        <span class="sr-only"> (unapplied filter changes)</span>
      {/if}
      <NavIcon name="chevron" size={14} />
    </Button>
  {/snippet}

  {#if hasUnappliedChanges}
    <div class="export-notice" role="status">
      <span class="export-notice-text">Unapplied filter changes</span>
      {#if onApplyFilters}
        <button type="button" class="export-notice-action" onclick={onApplyFilters}>Apply filters</button>
      {/if}
    </div>
    <hr />
    {#if onApplyAndExportCsv}
      <button type="button" class="export-primary-item" onclick={onApplyAndExportCsv}>Apply &amp; export CSV</button>
    {/if}
    {#if onExportJsonl && onApplyAndExportJsonl}
      <button type="button" class="export-primary-item" onclick={onApplyAndExportJsonl}>
        Apply &amp; export JSONL
      </button>
    {/if}
    <hr />
    <button type="button" class="export-secondary-item" onclick={onExportCsv}>Export current CSV</button>
    {#if onExportJsonl}
      <button type="button" class="export-secondary-item" onclick={onExportJsonl}>Export current JSONL</button>
    {/if}
  {:else}
    <button type="button" onclick={onExportCsv}>Export CSV</button>
    {#if onExportJsonl}
      <button type="button" onclick={onExportJsonl}>Export JSONL</button>
    {/if}
  {/if}
</Menu>

<style>
  :global(.export-trigger) {
    gap: 0.375rem;
  }

  :global(.export-trigger.has-unapplied) {
    border-color: var(--warning);
  }

  .export-dirty-dot {
    width: 0.4375rem;
    height: 0.4375rem;
    border-radius: var(--radius-pill);
    background: var(--warning);
    flex: none;
  }

  .export-notice {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem;
    margin: 0.125rem;
    padding: 0.5rem 0.625rem;
    border-radius: var(--radius-item);
    background: var(--warning-soft);
    color: var(--warning);
    font-size: var(--text-caption);
  }

  .export-notice-text {
    font-weight: 500;
    white-space: nowrap;
  }

  .export-notice-action.export-notice-action {
    width: auto;
    min-height: auto;
    padding: 0;
    border-radius: 0;
    background: transparent;
    color: var(--warning);
    font-size: var(--text-caption);
    font-weight: 600;
    text-decoration: underline;
    text-underline-offset: 0.15em;
    white-space: nowrap;
  }

  .export-notice-action.export-notice-action:hover,
  .export-notice-action.export-notice-action:focus-visible {
    background: transparent;
    opacity: 0.85;
  }

  .export-primary-item.export-primary-item {
    font-weight: 500;
  }

  .export-secondary-item.export-secondary-item {
    color: var(--foreground-muted);
    font-size: var(--text-control-sm);
  }
</style>
