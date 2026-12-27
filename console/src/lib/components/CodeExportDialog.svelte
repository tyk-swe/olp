<script module lang="ts">
  export type ExportLanguage = 'curl' | 'python' | 'typescript';

  export type ExportLanguageOption = { readonly value: ExportLanguage; readonly label: string };

  export const EXPORT_LANGUAGES: readonly ExportLanguageOption[] = [
    { value: 'curl', label: 'curl' },
    { value: 'python', label: 'Python' },
    { value: 'typescript', label: 'TypeScript' }
  ];

  function isExportLanguage(value: string): value is ExportLanguage {
    return value === 'curl' || value === 'python' || value === 'typescript';
  }
</script>

<script lang="ts">
  import type { Snippet } from 'svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import Dialog from '#lib/components/Dialog.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';

  let {
    title = 'Export code',
    description,
    languageGroupName,
    language = $bindable<ExportLanguage>('curl'),
    languages = EXPORT_LANGUAGES,
    snippet = '',
    badges = [],
    metaNote,
    controls,
    notice,
    fallback,
    onClose
  }: {
    title?: string;
    description: string;
    languageGroupName: string;
    language?: ExportLanguage;
    languages?: readonly ExportLanguageOption[];
    snippet?: string;
    badges?: readonly string[];
    metaNote?: string;
    controls?: Snippet;
    notice?: Snippet;
    fallback?: Snippet;
    onClose: () => void;
  } = $props();

  const visibleBadges = $derived(badges.map((badge) => badge.trim()).filter(Boolean));
</script>

<Dialog {title} {description} size="wide" {onClose}>
  <div class="export-body stack">
    {#if fallback}
      {@render fallback()}
    {:else}
      <div class="export-controls">
        <SegmentedRadioGroup
          label="Language"
          name={languageGroupName}
          value={language}
          items={languages}
          onChange={(value) => {
            if (isExportLanguage(value)) language = value;
          }}
        />
        {#if controls}
          {@render controls()}
        {/if}
      </div>

      {#if notice}
        {@render notice()}
      {/if}

      <div class="snippet-wrap">
        <div class="snippet-head">
          <div class="meta-pills">
            {#each visibleBadges as badge, index (index)}
              <span class="surface-pill mono">{badge}</span>
            {/each}
            {#if metaNote}
              <span class="template-note">{metaNote}</span>
            {/if}
          </div>
          <CopyButton value={snippet} context="code snippet" class="button button-sm" />
        </div>
        <CodeBlock label="Exported code snippet" maxHeight="26rem" data-testid="export-code-snippet">
          {snippet}
        </CodeBlock>
      </div>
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
