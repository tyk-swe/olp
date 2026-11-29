<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import {
    parseRealtimeTrace,
    type RealtimeTraceResult
  } from './realtimeTrace';

  let source = $state(
    '[\n  {"type":"input_audio_buffer.speech_started","audio_start_ms":120},\n  {"type":"input_audio_buffer.speech_stopped","audio_end_ms":840},\n  {"type":"response.created"},\n  {"type":"response.done"}\n]'
  );
  let trace = $state<RealtimeTraceResult | null>(null);

  function inspect() {
    trace = parseRealtimeTrace(source);
  }
</script>

<section class="card stack-card" aria-labelledby="realtime-trace-heading">
  <h2 id="realtime-trace-heading">Realtime event timeline</h2>
  <p class="section-help">
    Paste a native event array to inspect turn order, voice activity detection,
    interruption and timing. This local view runs no inference, opens no
    realtime session and sends no event content to the gateway. Browsers cannot
    send the bearer header the public realtime endpoint requires, so capture the
    trace with a supported SDK.
  </p>
  <div class="form-field">
    <label for="realtime-events">Native event JSON</label>
    <textarea
      id="realtime-events"
      class="mono"
      bind:value={source}
      rows="9"
      spellcheck="false"></textarea>
  </div>
  <button class="button button-secondary" type="button" onclick={inspect}>
    Inspect event order locally
  </button>
  {#if trace && !trace.ok}
    <Callout tone="danger">{trace.error}</Callout>
  {:else if trace && trace.value.length}
    <ol aria-label="Realtime event sequence">
      {#each trace.value as row (row.position)}
        <li>
          <strong>{row.position + 1}. {row.phase}</strong>
          <span>Role: {row.role}</span>
          {#if row.timing.length}<span>{row.timing.join(' · ')}</span>{/if}
        </li>
      {/each}
    </ol>
    <p class="section-help">
      Text, audio bytes, event IDs, tool arguments and opaque state are hidden
      from this timeline. Unknown event types remain unknown.
    </p>
  {/if}
</section>

<style>
  li {
    padding: 0.5rem 0;
    border-top: 1px solid var(--border-hairline);
  }
  li span {
    display: block;
    color: var(--foreground-muted);
    font-size: var(--text-control-sm);
  }
</style>
