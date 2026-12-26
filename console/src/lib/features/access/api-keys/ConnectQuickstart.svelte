<script lang="ts">
  import { onMount } from 'svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import {
    gatewayBaseUrl,
    sdkSnippet,
    targetsForExamples,
    type SdkExample,
    type SnippetOption,
    type SnippetTarget
  } from './sdkSnippets';

  let {
    route,
    sdks,
    secret,
    endpoint = '',
    target = $bindable<SnippetTarget | undefined>(undefined),
    heading,
    showCopyButton = true,
    onSelect
  }: {
    route: string;
    sdks: readonly SdkExample[];
    secret?: string;
    endpoint?: string;
    target?: SnippetTarget;
    heading?: string;
    showCopyButton?: boolean;
    onSelect?: (option: SnippetOption) => void;
  } = $props();

  const groupId = $props.id();
  let detectedOrigin = $state(typeof window !== 'undefined' ? window.location.origin : '');
  let chosenTarget = $state<SnippetTarget | undefined>(undefined);

  const options = $derived(targetsForExamples(sdks));
  const activeOption = $derived(options.find((option) => option.target === (target ?? chosenTarget)) ?? options[0]);
  const resolvedOrigin = $derived(endpoint || detectedOrigin);
  const baseUrl = $derived(activeOption ? gatewayBaseUrl(activeOption.example, resolvedOrigin) : '');
  const snippet = $derived(
    activeOption ? sdkSnippet(activeOption.example, secret, resolvedOrigin, route, activeOption.target) : ''
  );
  const targetItems = $derived(options.map((option) => ({ value: option.target, label: option.label })));

  onMount(() => {
    detectedOrigin = window.location.origin;
  });

  function selectTarget(value: string) {
    const option = options.find((item) => item.target === value);
    if (!option) return;
    chosenTarget = option.target;
    target = option.target;
    onSelect?.(option);
  }
</script>

{#if activeOption}
  <div class="quickstart">
    {#if heading}
      <h3>{heading}</h3>
    {/if}
    <div class="base-url-row">
      <span class="base-url-label">Base URL</span>
      <code>{baseUrl}</code>
      <CopyButton value={baseUrl} context="Gateway base URL" class="button button-sm button-quiet" />
    </div>
    {#if targetItems.length > 1}
      <SegmentedRadioGroup
        label="SDK / client"
        name={`quickstart-target-${groupId}`}
        value={activeOption.target}
        items={targetItems}
        onChange={selectTarget}
      />
    {/if}
    <CodeBlock label={`${activeOption.label} example`} code={snippet} />
    {#if showCopyButton}
      <div class="quickstart-actions">
        <CopyButton value={snippet} label="Copy snippet" copiedLabel="Snippet copied" />
      </div>
    {/if}
  </div>
{/if}

<style>
  .quickstart {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: 0.75rem;
  }

  h3 {
    margin: 0;
    font-size: var(--text-body);
    font-weight: 600;
  }

  .base-url-row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-tight);
    padding: 0.5rem 0.75rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-item);
    background: var(--surface-subtle);
  }

  .base-url-label {
    color: var(--foreground-muted);
    font-size: var(--text-control-sm);
    font-weight: 500;
  }

  .base-url-row code {
    min-width: 0;
    flex: 1 1 12rem;
    font-size: var(--text-control-sm);
    overflow-wrap: anywhere;
  }

  .quickstart-actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-tight);
  }
</style>
