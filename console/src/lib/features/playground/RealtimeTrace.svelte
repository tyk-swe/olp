<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import { parseRealtimeTrace, type RealtimeTraceResult } from './realtimeTrace';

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
  <TextareaField label="Native event JSON" class="mono" bind:value={source} rows={9} spellcheck="false" />
  <Button class="self-start" onclick={inspect}>Inspect event order locally</Button>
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
