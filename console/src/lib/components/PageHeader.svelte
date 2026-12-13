<script lang="ts">
  import type { Snippet } from 'svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';

  let {
    title,
    description,
    back,
    meta,
    actions
  }: {
    title: string;
    description?: string;
    back?: { href: string; label: string };
    meta?: Snippet;
    actions?: Snippet;
  } = $props();
</script>

<header class="page-head" class:compact={!description && !back}>
  <div class="heading">
    {#if back}
      <a class="back" href={back.href}>
        <NavIcon name="back" size={16} />
        {back.label}
      </a>
    {/if}
    <div class="title-row">
      <h1 class="page-title">{title}</h1>
      {#if meta}<div class="meta">{@render meta()}</div>{/if}
    </div>
    {#if description}<p class="page-description">{description}</p>{/if}
  </div>
  {#if actions}<div class="actions">{@render actions()}</div>{/if}
</header>

<style>
  .page-head {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem 1rem;
    margin-bottom: 1.25rem;
  }

  .heading {
    min-width: min(100%, 20rem);
    flex: 1 1 28rem;
  }

  .compact .heading {
    min-width: 0;
    flex: 1 1 auto;
  }

  .back {
    display: inline-flex;
    min-height: var(--control-height-sm);
    align-items: center;
    gap: 0.375rem;
    margin: 0 0 0.5rem -0.625rem;
    padding: 0.25rem 0.625rem;
    border-radius: var(--radius-field);
    color: var(--foreground-muted);
    font-size: var(--text-control-sm);
    font-weight: 500;
  }

  @media (hover: hover) {
    .back:hover {
      background: var(--surface-hover);
      color: var(--foreground);
    }
  }

  .title-row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem 0.875rem;
  }

  .meta,
  .actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem;
  }

  .actions:has(> :global(details[open])) {
    flex: 1 1 100%;
    min-width: 0;
  }

  @media (pointer: coarse) {
    .back {
      min-height: var(--control-height-touch);
    }
  }
</style>
