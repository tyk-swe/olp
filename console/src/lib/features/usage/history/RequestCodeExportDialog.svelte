<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import Dialog from '#lib/components/Dialog.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import { generateCodeSnippet, type ExportLanguage } from '#lib/features/playground/codeExport.js';
  import {
    normalizePlaygroundOperation,
    normalizePlaygroundSurface
  } from '#lib/features/playground/playgroundParams.js';
  import { stateTitle } from '#lib/format.js';
  import type { RequestDetail } from './api.js';

  const PLACEHOLDER_PROMPT = 'Replace with your test prompt.';

  let {
    data,
    routeSlug,
    playgroundHref = null,
    onClose
  }: { data: RequestDetail; routeSlug: string; playgroundHref?: string | null; onClose: () => void } = $props();

  let language = $state<ExportLanguage>('curl');

  const languages = [
    { value: 'curl', label: 'curl' },
    { value: 'python', label: 'Python' },
    { value: 'typescript', label: 'TypeScript' }
  ];

  const resolvedRoute = $derived(routeSlug.trim() || data.route?.trim() || '');
  const normalizedSurface = $derived(normalizePlaygroundSurface(data.surface));
  const rawOperation = $derived(data.operation?.trim() ?? '');
  const normalizedOperation = $derived(normalizePlaygroundOperation(rawOperation));
  const isGeneration = $derived(!rawOperation || normalizedOperation === 'generation');
  const exportable = $derived(normalizedSurface !== null && isGeneration);

  const unsupportedReason = $derived.by(() => {
    if (normalizedSurface === null) {
      const surfaceLabel = data.surface?.trim() || 'unknown';
      return `Code export only supports OpenAI, Anthropic, and Gemini client surfaces. This request used the "${surfaceLabel}" surface, so no runnable snippet was generated.`;
    }
    if (!isGeneration) {
      return `Code export generates chat and generation templates only. This request ran the ${stateTitle(rawOperation)} operation, so no runnable snippet was generated.`;
    }
    return '';
  });

  const snippet = $derived.by(() => {
    if (!exportable || !normalizedSurface) return '';
    return generateCodeSnippet(language, {
      model: resolvedRoute,
      surface: normalizedSurface,
      messages: [{ role: 'user', content: PLACEHOLDER_PROMPT }],
      stream: false
    });
  });
</script>

<Dialog
  title="Export code"
  description="Metadata-based template with placeholder message content and an $OLP_API_KEY environment variable placeholder. Production prompts, responses, and real API keys are never included."
  size="wide"
  {onClose}
>
  <div class="export-body stack">
    {#if exportable && normalizedSurface}
      <div class="export-controls">
        <SegmentedRadioGroup
          label="Language"
          name="request-export-language"
          value={language}
          items={languages}
          onChange={(value) => {
            if (value === 'curl' || value === 'python' || value === 'typescript') language = value;
          }}
        />
      </div>

      <div class="snippet-wrap">
        <div class="snippet-head">
          <div class="meta-pills">
            {#if resolvedRoute}
              <span class="surface-pill mono">{resolvedRoute}</span>
            {/if}
            <span class="surface-pill mono">{normalizedSurface}</span>
            <span class="template-note">Template only · uses $OLP_API_KEY</span>
          </div>
          <CopyButton value={snippet} context="code snippet" class="button button-sm" />
        </div>
        <CodeBlock label="Exported code snippet" maxHeight="26rem" data-testid="export-code-snippet">
          {snippet}
        </CodeBlock>
      </div>
    {:else}
      <Callout tone="warning">
        {unsupportedReason}
        {#snippet actions()}
          {#if playgroundHref}
            <a class="button button-secondary button-sm" href={playgroundHref}>Open in Playground</a>
          {/if}
        {/snippet}
      </Callout>
    {/if}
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
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem;
  }
  .meta-pills {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem;
  }
  .surface-pill {
    padding: 0.125rem 0.5rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-pill);
    background: var(--surface-subtle);
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .template-note {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .snippet-wrap :global(.code-block) {
    margin: 0;
  }
</style>
