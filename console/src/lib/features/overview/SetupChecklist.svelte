<script lang="ts">
  import { resolve } from '$app/paths';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import type { SetupProgress } from './setupProgress.js';

  const { progress, compact = false }: { progress: SetupProgress; compact?: boolean } = $props();
  const current = $derived(progress.steps.find((step) => step.current));
</script>

{#if compact}
  <div class="remaining">
    {#if progress.nextStep}
      <a class="button button-secondary button-sm" href={resolve(progress.nextStep.href)}>
        {progress.nextStep.label}
        <NavIcon name="arrow" size={14} />
      </a>
    {:else if current}
      <p class="muted">{current.permissionNote}</p>
    {/if}
  </div>
{:else}
  <section class="checklist" aria-labelledby="setup-checklist-title">
    <div class="overview-heading">
      <h2 id="setup-checklist-title">Set up your gateway</h2>
      <span class="completion">{progress.completeCount} of {progress.steps.length} complete</span>
    </div>
    <ol>
      {#each progress.steps as step, index (step.label)}
        <li class:complete={step.complete} class:current={step.current}>
          <span class="marker" aria-hidden="true">
            {#if step.complete}
              <NavIcon name="check" size={14} />
            {:else}
              {index + 1}
            {/if}
          </span>
          <div>
            <a
              href={resolve(step.href)}
              aria-current={step.current ? 'step' : undefined}
              class={step === progress.nextStep ? 'button button-primary button-sm' : undefined}
            >
              {#if step.complete}<span class="sr-only">Completed, </span>{/if}
              {step.label}
              {#if step === progress.nextStep}<NavIcon name="arrow" size={14} />{/if}
            </a>
            {#if step.current && step.permissionNote}<p>{step.permissionNote}</p>{/if}
          </div>
        </li>
      {/each}
    </ol>
  </section>
{/if}

<style>
  .checklist {
    min-width: 0;
    padding: var(--pad-card);
  }
  .remaining {
    margin-top: 0.75rem;
    font-size: var(--text-control-sm);
  }
  .completion {
    color: var(--foreground-subtle);
    font-size: var(--text-control-sm);
    font-variant-numeric: tabular-nums;
  }
  ol {
    margin-top: 1rem;
  }
  li {
    position: relative;
    display: grid;
    grid-template-columns: 1.5rem minmax(0, 1fr);
    gap: 0.75rem;
    align-items: start;
  }
  li + li {
    margin-top: 0.75rem;
  }
  li:not(:last-child)::after {
    content: '';
    position: absolute;
    top: 1.5rem;
    bottom: -0.75rem;
    left: 0.75rem;
    border-left: 1px solid var(--border);
  }
  .marker {
    display: grid;
    height: 1.5rem;
    place-items: center;
    border: 1px solid var(--border);
    border-radius: 50%;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    font-variant-numeric: tabular-nums;
  }
  .current .marker {
    border-color: var(--foreground);
    color: var(--foreground);
    font-weight: 600;
  }
  .complete .marker {
    border-color: var(--success-soft);
    background: var(--success-soft);
    color: var(--success);
  }
  a:not(.button) {
    display: inline-flex;
    min-height: 1.5rem;
    align-items: center;
    font-weight: 500;
  }
  .complete a {
    color: var(--foreground-subtle);
  }
  li p {
    margin-top: 0.375rem;
    color: var(--foreground-muted);
    font-size: var(--text-control-sm);
  }
  @media (hover: hover) {
    a:not(.button):hover {
      text-decoration: underline;
      text-underline-offset: 3px;
    }
  }
  @media (pointer: coarse) {
    a:not(.button) {
      min-height: var(--control-height-touch);
    }
    li + li {
      margin-top: 0.375rem;
    }
    .marker {
      margin-top: 0.625rem;
    }
    li:not(:last-child)::after {
      top: 2.125rem;
      bottom: -1rem;
    }
  }
</style>
