<script lang="ts">
  import NavIcon from '#lib/components/NavIcon.svelte';
  import StatusBadge, { type StatusTone } from '#lib/components/StatusBadge.svelte';
  import type { IconName } from '#lib/components/icons.js';
  type Item = {
    value: string;
    label: string;
    icon?: IconName;
    badge?: string | number;
    badgeTone?: StatusTone;
    badgeSrLabel?: string;
  };
  let {
    label,
    name,
    value,
    items,
    iconsOnly = false,
    hideLabel = false,
    disabled = false,
    onChange
  }: {
    label: string;
    name: string;
    value: string;
    items: readonly Item[];
    iconsOnly?: boolean;
    hideLabel?: boolean;
    disabled?: boolean;
    onChange: (value: string) => void;
  } = $props();
</script>

<fieldset {disabled}>
  <legend class:sr-only={iconsOnly || hideLabel}>{label}</legend>
  <div class="segmented-root">
    {#each items as item (item.value)}
      <label class="segmented-item" class:disabled title={iconsOnly ? item.label : undefined}>
        <input
          type="radio"
          {name}
          value={item.value}
          checked={value === item.value}
          {disabled}
          onchange={() => !disabled && onChange(item.value)}
        />
        <span class={['segment', { 'icon-only': iconsOnly && item.icon }]}>
          {#if item.icon}<NavIcon name={item.icon} size={16} />{/if}
          <span class:sr-only={iconsOnly && item.icon}>{item.label}</span>
          {#if item.badge !== undefined && !iconsOnly}
            <StatusBadge
              label={String(item.badge)}
              tone={item.badgeTone ?? 'warning'}
              srLabel={item.badgeSrLabel}
              class="segment-badge"
            />
          {/if}
        </span>
      </label>
    {/each}
  </div>
</fieldset>

<style>
  fieldset {
    min-width: 0;
    max-width: 100%;
  }
  legend {
    margin-bottom: 0.375rem;
    padding: 0;
    font-weight: 500;
  }
  .segmented-root {
    display: inline-flex;
    max-width: 100%;
    flex-wrap: nowrap;
    overflow-x: auto;
    overscroll-behavior-x: contain;
    scrollbar-width: none;
    gap: 2px;
    padding: 2px;
    border: 1px solid var(--border-field);
    border-radius: var(--radius-card);
    background: var(--surface-subtle);
  }
  .segmented-root::-webkit-scrollbar {
    display: none;
  }
  .segmented-item {
    position: relative;
    flex: 0 0 auto;
    cursor: pointer;
  }
  .segmented-item.disabled {
    cursor: not-allowed;
  }
  input {
    position: absolute;
    width: 1px;
    height: 1px;
    opacity: 0;
  }
  .segment {
    display: flex;
    min-width: var(--control-height-sm);
    min-height: var(--control-height-sm);
    align-items: center;
    justify-content: center;
    gap: 0.375rem;
    padding: 0.25rem 0.75rem;
    border: 1px solid transparent;
    border-radius: var(--radius-item);
    color: var(--foreground-muted);
    font-size: var(--text-control-sm);
    font-weight: 500;
    white-space: nowrap;
  }
  .segment.icon-only {
    padding-inline: 0.375rem;
  }
  @media (hover: hover) {
    .segmented-item:not(.disabled):hover .segment {
      color: var(--foreground);
    }
  }
  input:focus-visible + .segment {
    outline: 2px solid var(--focus);
    outline-offset: 1px;
  }
  input:checked + .segment {
    border-color: var(--border-selected);
    background: var(--surface-selected);
    color: var(--foreground);
  }
  input:disabled + .segment {
    opacity: 0.6;
  }
  @media (pointer: coarse) {
    .segment {
      min-width: var(--control-height-touch);
      min-height: var(--control-height-touch);
    }
  }
  @media (forced-colors: active) {
    input:checked + .segment {
      border: 2px solid Highlight;
    }
  }
</style>
