<script lang="ts">
  import { untrack, type Snippet } from 'svelte';

  let {
    label = 'Advanced',
    open = false,
    defer = false,
    opened = $bindable(untrack(() => open)),
    badge,
    children
  }: {
    label?: string;
    open?: boolean;
    defer?: boolean;
    opened?: boolean;
    badge?: Snippet;
    children: Snippet;
  } = $props();

  $effect(() => {
    if (open) opened = true;
  });
</script>

<details
  class="advanced"
  {open}
  ontoggle={(event) => {
    if (event.currentTarget.open) opened = true;
  }}
>
  <summary>
    {label}{#if badge}{@render badge()}{/if}
  </summary>
  {#if !defer || open || opened}<div class="content">{@render children()}</div>{/if}
</details>

<style>
  .advanced {
    border-top: 1px solid var(--border-hairline);
  }

  summary {
    display: flex;
    width: fit-content;
    min-height: var(--control-height-touch);
    align-items: center;
    gap: 0.625rem;
    border-radius: var(--radius-item);
    color: var(--foreground-muted);
    font-weight: 500;
    list-style: none;
  }

  summary::-webkit-details-marker {
    display: none;
  }

  summary::before {
    content: '';
    width: 0.4rem;
    height: 0.4rem;
    border-right: 1.5px solid currentColor;
    border-bottom: 1.5px solid currentColor;
    transform: rotate(-45deg);
    transition: transform var(--duration-popover) var(--ease-out);
  }

  .advanced[open] > summary::before {
    transform: rotate(45deg);
  }

  @media (hover: hover) {
    summary:hover {
      color: var(--foreground);
    }
  }

  .content {
    display: grid;
    gap: 1rem;
    padding-bottom: 1rem;
  }
</style>
