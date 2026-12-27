<script lang="ts">
  import { resolve } from '$app/paths';
  import Button from '#lib/components/Button.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import type { SetupProgress } from './setupProgress.js';

  const {
    progress,
    compact = false,
    canCollapse = false,
    onCollapse,
    onExpand,
    onOpenQuickstart
  }: {
    progress: SetupProgress;
    compact?: boolean;
    canCollapse?: boolean;
    onCollapse?: () => void;
    onExpand?: () => void;
    onOpenQuickstart?: () => void;
  } = $props();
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
    {#if onExpand}
      <Button variant="quiet" small data-checklist-toggle="expand" onclick={onExpand}>Show checklist</Button>
    {/if}
  </div>
{:else}
  <section class="checklist" aria-labelledby="setup-checklist-title">
    <div class="overview-heading">
      <h2 id="setup-checklist-title">Set up your gateway</h2>
      <div class="heading-meta">
        <span class="completion">{progress.completeCount} of {progress.steps.length} complete</span>
        {#if canCollapse && onCollapse}
          <Button variant="quiet" small data-checklist-toggle="collapse" onclick={onCollapse}>Hide checklist</Button>
        {/if}
      </div>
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
            <div class="step-actions">
              <a
                href={resolve(step.href)}
                aria-current={step.current ? 'step' : undefined}
                class={step === progress.nextStep ? 'button button-primary button-sm' : undefined}
              >
                {#if step.complete}<span class="sr-only">Completed, </span>{/if}
                {step.label}
                {#if step === progress.nextStep}<NavIcon name="arrow" size={14} />{/if}
              </a>
              {#if index === 0 && !step.complete && progress.canImportLiteLLM}
                <a
                  class="button button-secondary button-sm"
                  href={`${resolve('settings/configuration')}?format=litellm`}
                  aria-label={`Import LiteLLM config (${step.label})`}
                >
                  Import LiteLLM config
                </a>
              {/if}
              {#if index === 0 && !step.complete && progress.canImportPortkey}
                <a
                  class="button button-secondary button-sm"
                  href={`${resolve('settings/configuration')}?format=portkey`}
                  aria-label={`Import Portkey config (${step.label})`}
                >
                  Import Portkey config
                </a>
              {/if}
              {#if index === 3 && !step.complete && onOpenQuickstart}
                <Button variant="secondary" small srContext={step.label} onclick={onOpenQuickstart}>
                  <NavIcon name="code" size={14} /> Quickstart
                </Button>
              {/if}
            </div>
            {#if step.current && step.permissionNote}
              <p>{step.permissionNote}</p>
            {:else if step.current && step.description}
              <p>{step.description}</p>
            {/if}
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
  .heading-meta {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem;
  }
  .remaining {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem;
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
    background: var(--foreground);
    color: var(--canvas);
    font-weight: 600;
  }
  .complete .marker {
    border-color: var(--success-soft);
    background: var(--success-soft);
    color: var(--success);
  }
  .step-actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem;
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
