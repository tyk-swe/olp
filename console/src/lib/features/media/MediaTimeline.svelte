<script lang="ts">
  import type { MediaJob } from './api';
  import { mediaTimeline } from './mediaTimeline';
  import { formatDate } from '#lib/format.js';

  let { job }: { job: MediaJob } = $props();
  const timeline = $derived(mediaTimeline(job));
</script>

<section class="media-timeline" aria-labelledby="media-timeline-heading">
  <h3 id="media-timeline-heading">Timeline</h3>
  <ol>
    {#each timeline.recorded as event (`${event.label}-${event.at}`)}
      <li>
        <strong>{event.label}</strong>
        <time datetime={event.at}>{formatDate(event.at)}</time>
        <span>{event.detail}</span>
      </li>
    {/each}
  </ol>
  {#if timeline.expiry}<p>
      Retention deadline: <time datetime={timeline.expiry}>{formatDate(timeline.expiry)}</time>
    </p>{/if}
</section>

<style>
  .media-timeline {
    display: grid;
    gap: var(--space-tight);
    padding-top: var(--space);
    border-top: 1px solid var(--border-hairline);
  }
  li {
    padding: 0.375rem 0;
  }
  li strong {
    font-weight: 500;
  }
  li time,
  li span {
    display: block;
    color: var(--foreground-muted);
    font-size: var(--text-control-sm);
  }
  p {
    color: var(--foreground-muted);
    font-size: var(--text-control-sm);
  }
</style>
