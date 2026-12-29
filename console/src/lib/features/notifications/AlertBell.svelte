<script lang="ts">
  import { tick } from 'svelte';
  import { afterNavigate } from '$app/navigation';
  import { resolve } from '$app/paths';
  import { createQuery } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { formatDate } from '#lib/format.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { notificationQueries } from './api';
  import { alertEvidenceSummary } from './presentation';
  import { ruleEvents } from './ruleDraft';

  const access = useRole();
  const canViewCount = $derived(access.allows('GET /api/v1/notifications/alerts/count'));
  const canViewAlerts = $derived(access.allows('GET /api/v1/notifications/alerts'));

  const panelId = $props.id();
  let panel = $state<HTMLDivElement>();
  let open = $state(false);

  async function toggle() {
    open = !open;
    if (open) {
      await tick();
      panel?.focus();
    }
  }
  let container = $state<HTMLDivElement>();

  const countQuery = createQuery(() => ({ ...notificationQueries.openAlertCount(), enabled: canViewCount }));

  const previewQuery = createQuery(() => ({
    ...notificationQueries.openAlertPreview(),
    enabled: open && canViewAlerts
  }));

  const openCount = $derived(countQuery.data?.open_count ?? 0);
  const badgeText = $derived(openCount > 99 ? '99+' : String(openCount));
  const buttonLabel = $derived(openCount > 0 ? `Alerts (${openCount} open)` : 'Alerts');

  afterNavigate(() => {
    open = false;
  });

  function onWindowKeydown(event: KeyboardEvent) {
    if (open && event.key === 'Escape') {
      open = false;
      container?.querySelector('button')?.focus();
    }
  }

  function closeOutside(event: Event) {
    if (!open || !container) return;
    if (event.target instanceof Node && !container.contains(event.target)) {
      open = false;
    }
  }
</script>

<svelte:window onkeydown={onWindowKeydown} onclick={closeOutside} onfocusin={closeOutside} />

{#if canViewCount}
  <div class="alert-bell" bind:this={container}>
    <Button
      class="bell-trigger"
      variant="quiet"
      icon
      aria-label={buttonLabel}
      aria-expanded={open}
      aria-haspopup="dialog"
      aria-controls={open ? panelId : undefined}
      onclick={toggle}
    >
      <NavIcon name="bell" />
      {#if openCount > 0}
        <span class="bell-badge" aria-hidden="true">{badgeText}</span>
      {/if}
    </Button>

    {#if open}
      <div class="bell-popover" id={panelId} bind:this={panel} tabindex="-1" role="dialog" aria-label="Open alerts">
        <div class="bell-header">
          <strong>Open alerts</strong>
          {#if openCount > 0}
            <span class="bell-count">{openCount}</span>
          {/if}
        </div>

        {#if !canViewAlerts}
          <p class="bell-empty">Open the Alerts view to review findings.</p>
        {:else if previewQuery.isPending}
          <div class="bell-empty"><Skeleton label="Loading open alerts…" rows={2} /></div>
        {:else if previewQuery.isError}
          <p class="bell-empty">Alerts could not be loaded.</p>
        {:else if !previewQuery.data?.items.length}
          <p class="bell-empty">No open alerts.</p>
        {:else}
          <ul class="bell-list">
            {#each previewQuery.data.items as finding (finding.id)}
              <li>
                <a class="bell-item" href={resolve('notifications/alerts')} onclick={() => (open = false)}>
                  <span class="bell-item-title">{ruleEvents[finding.event].label}</span>
                  <span class="bell-item-meta">
                    {finding.project_name ?? 'Installation-wide'} · {alertEvidenceSummary(finding)}
                  </span>
                  <span class="bell-item-time">{formatDate(finding.last_triggered_at)}</span>
                </a>
              </li>
            {/each}
          </ul>
        {/if}

        {#if canViewAlerts}
          <div class="bell-footer">
            <a class="bell-all" href={resolve('notifications/alerts')} onclick={() => (open = false)}>
              View all alerts
            </a>
          </div>
        {/if}
      </div>
    {/if}
  </div>
{/if}

<style>
  .alert-bell {
    position: relative;
    display: inline-flex;
    align-items: center;
  }

  .alert-bell :global(.bell-trigger) {
    position: relative;
  }

  .bell-badge {
    position: absolute;
    top: 0.15rem;
    right: 0.1rem;
    min-width: 1.1rem;
    height: 1.1rem;
    padding: 0 0.25rem;
    border-radius: var(--radius-pill);
    background: var(--danger);
    color: var(--canvas);
    font-size: 0.6875rem;
    font-weight: 600;
    line-height: 1.1rem;
    text-align: center;
    pointer-events: none;
  }

  .bell-popover {
    position: absolute;
    z-index: 40;
    top: calc(100% + 0.35rem);
    right: 0;
    width: min(22rem, calc(100vw - 1.5rem));
    border: 1px solid var(--border);
    border-radius: var(--radius-panel);
    background: var(--surface);
    color: var(--foreground);
    box-shadow: var(--shadow-popover);
    overflow-y: auto;
    max-height: calc(100dvh - 4rem);
  }

  @media (max-width: 30rem) {
    .alert-bell {
      position: static;
    }
    .bell-popover {
      right: 0.75rem;
    }
  }

  .bell-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 0.75rem 0.9rem;
    border-bottom: 1px solid var(--border-hairline);
    font-size: var(--text-control-sm);
  }

  .bell-count {
    padding: 0.1rem 0.45rem;
    border-radius: 999px;
    background: var(--surface-subtle);
    color: var(--foreground-muted);
    font-size: 0.75rem;
    font-weight: 600;
  }

  .bell-empty {
    margin: 0;
    padding: 1rem 0.9rem;
    color: var(--foreground-muted);
    font-size: var(--text-control-sm);
  }

  .bell-list {
    margin: 0;
    padding: 0;
    list-style: none;
    max-height: 24rem;
    overflow-y: auto;
  }

  .bell-list li + li {
    border-top: 1px solid var(--border-hairline);
  }

  .bell-item {
    display: flex;
    flex-direction: column;
    gap: 0.15rem;
    padding: 0.65rem 0.9rem;
    color: inherit;
    text-decoration: none;
  }

  @media (hover: hover) {
    .bell-item:hover {
      background: var(--surface-hover);
    }
  }

  .bell-item-title {
    font-size: var(--text-control-sm);
    font-weight: 500;
  }

  .bell-item-meta {
    color: var(--foreground-muted);
    font-size: 0.8125rem;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .bell-item-time {
    color: var(--foreground-subtle);
    font-size: 0.75rem;
  }

  .bell-footer {
    padding: 0.6rem 0.9rem;
    border-top: 1px solid var(--border-hairline);
    text-align: right;
  }

  .bell-all {
    color: var(--foreground);
    font-size: var(--text-control-sm);
    font-weight: 500;
    text-decoration: underline;
    text-decoration-color: var(--border-strong);
    text-underline-offset: 3px;
  }
</style>
