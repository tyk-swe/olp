<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import CodeExportDialog, { type ExportLanguage } from '#lib/components/CodeExportDialog.svelte';
  import { generateCodeSnippet } from '#lib/features/playground/codeExport.js';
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

{#snippet unsupportedFallback()}
  <Callout tone="warning">
    {unsupportedReason}
    {#snippet actions()}
      {#if playgroundHref}
        <a class="button button-secondary button-sm" href={playgroundHref}>Open in Playground</a>
      {/if}
    {/snippet}
  </Callout>
{/snippet}

<CodeExportDialog
  description="Metadata-based template with placeholder message content and an $OLP_API_KEY environment variable placeholder. Production prompts, responses, and real API keys are never included."
  languageGroupName="request-export-language"
  bind:language
  {snippet}
  badges={normalizedSurface ? (resolvedRoute ? [resolvedRoute, normalizedSurface] : [normalizedSurface]) : []}
  metaNote="Template only · uses $OLP_API_KEY"
  fallback={!exportable || !normalizedSurface ? unsupportedFallback : undefined}
  {onClose}
/>
