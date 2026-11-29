<script lang="ts">
  import { resolve } from '$app/paths';
  import Callout from '#lib/components/Callout.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import type { SetupProgress } from './setupProgress';

  const {
    progress,
    onRetry
  }: { progress: SetupProgress; onRetry: () => void } = $props();
</script>

<section class="card section checklist" aria-labelledby="setup-checklist-title">
  <div class="section-heading">
    <h2 id="setup-checklist-title">
      {progress.complete ? 'Setup complete' : 'Publish your first route'}
    </h2>
    <span class="section-help completion">
      {progress.loading
        ? 'Checking…'
        : progress.failed
          ? 'Unknown'
          : `${progress.completeCount} of 5`}
    </span>
  </div>

  <div
    class="progress"
    role="progressbar"
    aria-label="Installation setup"
    aria-valuemin="0"
    aria-valuemax="5"
    aria-valuenow={progress.settled ? progress.completeCount : undefined}
  >
    <span class={`progress-${progress.completeCount}`}></span>
  </div>

  {#if progress.failed}
    <div class="failure">
      <Callout tone="danger">
        Setup progress could not be refreshed.
        {#snippet actions()}<button
            class="button button-secondary button-sm"
            type="button"
            onclick={onRetry}
          >
            Try again
          </button>{/snippet}
      </Callout>
    </div>
  {/if}

  {#if progress.complete}
    <p class="section-help summary">
      Your provider, models, route, and API key are configured.
    </p>
  {:else}
    <ol>
      {#each progress.steps as step, index (step.label)}
        <li class:complete={step.complete} class:current={step.current}>
          <span class="marker" aria-hidden="true">
            {#if step.complete}
              <NavIcon name="check" size={16} />
            {:else}
              {index + 1}
            {/if}
          </span>
          <div>
            <a
              href={resolve(step.href)}
              aria-current={step.current ? 'step' : undefined}
            >
              {step.label}
            </a>
            <p>{step.description}</p>
            {#if step.permissionNote}<p>{step.permissionNote}</p>{/if}
          </div>
        </li>
      {/each}
    </ol>
  {/if}
</section>

<style>
  .checklist {
    padding: var(--pad-card);
  }

  .checklist .section-heading {
    display: flex;
    align-items: baseline;
  }

  .completion {
    font-variant-numeric: tabular-nums;
    white-space: nowrap;
  }

  .progress {
    height: 0.25rem;
    overflow: hidden;
    border-radius: var(--radius-pill);
    background: var(--surface-hover);
  }

  .progress span {
    display: block;
    height: 100%;
    background: var(--foreground);
    transform-origin: left;
    transition: transform var(--duration-dialog) var(--ease-out);
  }

  .progress-0 {
    transform: scaleX(0);
  }
  .progress-1 {
    transform: scaleX(0.2);
  }
  .progress-2 {
    transform: scaleX(0.4);
  }
  .progress-3 {
    transform: scaleX(0.6);
  }
  .progress-4 {
    transform: scaleX(0.8);
  }
  .progress-5 {
    transform: scaleX(1);
  }

  .failure,
  .summary {
    margin-top: var(--space);
  }

  ol {
    margin-top: 0.5rem;
  }

  li {
    display: grid;
    grid-template-columns: 1.5rem minmax(0, 1fr);
    gap: 0.75rem;
    padding: 0.875rem 0;
    font-size: var(--text-body-sm);
    line-height: 1.5;
  }

  li + li {
    border-top: 1px solid var(--border-hairline);
  }

  li:last-child {
    padding-bottom: 0;
  }

  .marker {
    display: flex;
    height: 1.5em;
    align-items: center;
    justify-content: center;
    color: var(--foreground-muted);
    font-variant-numeric: tabular-nums;
  }

  .current .marker {
    color: var(--foreground);
    font-weight: 600;
  }

  .complete .marker {
    color: var(--success);
  }

  a {
    font-weight: 500;
    text-decoration: underline;
    text-decoration-color: var(--border-strong);
    text-underline-offset: 4px;
  }

  .current a {
    font-weight: 600;
  }

  .complete a {
    color: var(--foreground-muted);
  }

  li p {
    margin-top: 0.125rem;
    color: var(--foreground-muted);
  }

  @media (hover: hover) {
    a:hover {
      text-decoration-color: currentColor;
    }
  }

  @media (pointer: coarse) {
    .marker {
      height: var(--control-height-touch);
    }

    a {
      display: inline-flex;
      min-height: var(--control-height-touch);
      align-items: center;
    }
  }
</style>
