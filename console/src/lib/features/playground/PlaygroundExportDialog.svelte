<script lang="ts">
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import Dialog from '#lib/components/Dialog.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { generateCodeSnippet, type ExportLanguage } from './codeExport';
  import type { PlaygroundState } from './playgroundState.svelte';
  import { parseMaxOutputTokens, parseTemperature, parseTopP } from './validation';

  let { playground, onClose }: { playground: PlaygroundState; onClose: () => void } = $props();

  let language = $state<ExportLanguage>('curl');
  let selectedLaneIndex = $state('0');

  const languages = [
    { value: 'curl', label: 'curl' },
    { value: 'python', label: 'Python' },
    { value: 'typescript', label: 'TypeScript' }
  ];

  const isCompare = $derived(playground.viewMode === 'compare');
  const laneOptions = $derived(
    playground.compare.lanes.map((lane, index) => ({
      value: String(index),
      label: lane.model.trim() || `Lane ${index + 1}`
    }))
  );

  const activeLane = $derived(
    isCompare ? (playground.compare.lanes[Number(selectedLaneIndex)] ?? playground.compare.lanes[0]) : null
  );

  const snippet = $derived.by(() => {
    const temp = parseTemperature(playground.temperature);
    const topP = parseTopP(playground.topP);
    const maxTokens = parseMaxOutputTokens(playground.maxOutputTokens);

    const model = isCompare ? (activeLane?.model.trim() ?? '') : playground.model.trim();
    const baseMessages = isCompare ? (activeLane?.messages ?? []) : playground.messages;
    const draftPrompt = isCompare ? playground.compare.followUpInput.trim() : playground.input.trim();
    const messages =
      draftPrompt && (baseMessages.length === 0 || baseMessages.at(-1)?.content !== draftPrompt)
        ? [...baseMessages, { role: 'user' as const, content: draftPrompt }]
        : baseMessages;

    return generateCodeSnippet(language, {
      model,
      surface: playground.surface,
      system: playground.systemPrompt,
      messages,
      temperature: temp.ok ? temp.value : undefined,
      topP: topP.ok ? topP.value : undefined,
      maxOutputTokens: maxTokens.ok ? maxTokens.value : undefined,
      stream: isCompare ? playground.compare.streamEnabled : playground.streamEnabled
    });
  });
</script>

<Dialog
  title="Export code"
  description="Copy a runnable snippet targeting the active route slug and client surface."
  size="wide"
  {onClose}
>
  <div class="export-body stack">
    <div class="export-controls">
      <SegmentedRadioGroup
        label="Language"
        name="playground-export-language"
        value={language}
        items={languages}
        onChange={(value) => {
          if (value === 'curl' || value === 'python' || value === 'typescript') language = value;
        }}
      />
      {#if isCompare && laneOptions.length > 1}
        <SelectField label="Route lane" bind:value={selectedLaneIndex} options={laneOptions} />
      {/if}
    </div>

    <div class="snippet-wrap">
      <div class="snippet-head">
        <span class="surface-pill mono">{playground.surface}</span>
        <CopyButton value={snippet} ariaLabel="Copy code snippet" class="button button-sm" />
      </div>
      <CodeBlock label="Exported code snippet" maxHeight="26rem" data-testid="export-code-snippet">{snippet}</CodeBlock>
    </div>
  </div>
</Dialog>

<style>
  .export-controls {
    display: flex;
    flex-wrap: wrap;
    align-items: end;
    justify-content: space-between;
    gap: 1rem;
  }
  .snippet-wrap {
    display: grid;
    gap: 0.5rem;
    min-width: 0;
  }
  .snippet-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem;
  }
  .surface-pill {
    padding: 0.125rem 0.5rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-pill);
    background: var(--surface-subtle);
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .snippet-wrap :global(.code-block) {
    margin: 0;
  }
</style>
