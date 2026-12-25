<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import Dialog from '#lib/components/Dialog.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { nativeObject } from '#lib/nativeJson.js';
  import { generateCodeSnippet, type ExportLanguage } from './codeExport';
  import { nativeOperationRequest } from './nativeOperation';
  import type { PlaygroundState } from './playgroundState.svelte';
  import { parseNativeValue } from './publicGateway';
  import {
    parseMaxOutputTokens,
    parseResponseSchema,
    parseRoutingPreferences,
    parseTemperature,
    parseTools,
    parseTopP
  } from './validation';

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

  const targetBadge = $derived.by(() => {
    if (isCompare) return playground.surface;
    if (playground.composer !== 'advanced') return playground.surface;
    if (playground.activeOperation === 'translation') return 'audio/translations';
    if (playground.plan.kind === 'native') return playground.plan.dialect;
    if (playground.nativeDialect.trim()) return playground.nativeDialect.trim();
    if (playground.activeOperation !== 'generation') return playground.activeOperation;
    return playground.surface;
  });

  const exportResult = $derived.by(() => {
    const warnings: string[] = [];
    const temp = parseTemperature(playground.temperature);
    const topP = parseTopP(playground.topP);
    const maxTokens = parseMaxOutputTokens(playground.maxOutputTokens);

    if (isCompare) {
      const model = activeLane?.model.trim() ?? '';
      const baseMessages = activeLane?.messages ?? [];
      const draftPrompt = playground.compare.followUpInput.trim();
      const messages =
        draftPrompt && (baseMessages.length === 0 || baseMessages.at(-1)?.content !== draftPrompt)
          ? [...baseMessages, { role: 'user' as const, content: draftPrompt }]
          : baseMessages;

      return {
        warnings,
        snippet: generateCodeSnippet(language, {
          model,
          surface: playground.surface,
          system: playground.systemPrompt,
          messages,
          temperature: temp.ok ? temp.value : undefined,
          topP: topP.ok ? topP.value : undefined,
          maxOutputTokens: maxTokens.ok ? maxTokens.value : undefined,
          stream: playground.compare.streamEnabled
        })
      };
    }

    const routing = parseRoutingPreferences(playground.routing);
    if (!routing.ok) {
      warnings.push(`Routing preferences: ${routing.error}`);
    }

    const model = playground.model.trim();

    if (playground.composer === 'advanced') {
      const operation = playground.activeOperation;
      if (operation === 'translation') {
        return {
          warnings,
          snippet: generateCodeSnippet(language, {
            model,
            surface: playground.surface,
            messages: [],
            stream: false,
            composer: 'advanced',
            operation,
            routing: routing.ok ? routing.value : undefined,
            audio: {
              fileName: playground.audioFiles?.[0]?.name,
              prompt: playground.audioPrompt,
              temperature: playground.audioTemperature,
              format: playground.audioFormat
            }
          })
        };
      }

      const nativeDialect =
        playground.plan.kind === 'native'
          ? playground.plan.dialect
          : playground.nativeDialect.trim() ||
            (playground.inspectDialect === 'openai-completions' ? 'openai-completions' : '');

      if (nativeDialect) {
        const parsedNative = nativeOperationRequest(playground.rawJson, model || 'your-route-slug', nativeDialect);
        if (!parsedNative.ok) {
          warnings.push(`Request JSON: ${parsedNative.error}`);
        }
      } else {
        const parsedRaw = parseNativeValue(playground.rawJson, 'The request document must be valid JSON.');
        if (!parsedRaw.ok) {
          warnings.push(`Request JSON: ${parsedRaw.error}`);
        } else if (!nativeObject(parsedRaw.value)) {
          warnings.push('Request JSON: The request document must be a JSON object.');
        }
      }

      return {
        warnings,
        snippet: generateCodeSnippet(language, {
          model,
          surface: playground.surface,
          messages: [],
          stream: playground.streamEnabled,
          composer: 'advanced',
          operation,
          nativeDialect: nativeDialect || undefined,
          rawJson: playground.rawJson,
          routing: routing.ok ? routing.value : undefined
        })
      };
    }

    const tools =
      playground.mode === 'tools' ? parseTools(playground.toolsJson) : ({ ok: true, value: undefined } as const);
    if (!tools.ok) {
      warnings.push(`Tools JSON: ${tools.error}`);
    }

    const responseSchema =
      playground.mode === 'structured'
        ? parseResponseSchema(playground.schemaJson)
        : ({ ok: true, value: undefined } as const);
    if (!responseSchema.ok) {
      warnings.push(`JSON Schema: ${responseSchema.error}`);
    }

    const baseMessages = playground.messages;
    const draftPrompt = playground.input.trim();
    const messages =
      draftPrompt && (baseMessages.length === 0 || baseMessages.at(-1)?.content !== draftPrompt)
        ? [...baseMessages, { role: 'user' as const, content: draftPrompt }]
        : baseMessages;

    return {
      warnings,
      snippet: generateCodeSnippet(language, {
        model,
        surface: playground.surface,
        system: playground.systemPrompt,
        messages,
        temperature: temp.ok ? temp.value : undefined,
        topP: topP.ok ? topP.value : undefined,
        maxOutputTokens: maxTokens.ok ? maxTokens.value : undefined,
        stream: playground.streamEnabled,
        composer: 'basic',
        operation: 'generation',
        tools: tools.ok ? tools.value : undefined,
        responseSchema: responseSchema.ok ? responseSchema.value : undefined,
        routing: routing.ok ? routing.value : undefined
      })
    };
  });

  const snippet = $derived(exportResult.snippet);
  const warnings = $derived(exportResult.warnings);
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

    {#if warnings.length > 0}
      <div data-testid="export-validation-warnings">
        <Callout tone="warning" title="Some request fields could not be exported">
          <ul class="warning-list">
            {#each warnings as warning (warning)}
              <li>{warning}</li>
            {/each}
          </ul>
        </Callout>
      </div>
    {/if}

    <div class="snippet-wrap">
      <div class="snippet-head">
        <span class="surface-pill mono">{targetBadge}</span>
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
  .warning-list {
    margin: 0;
    padding-left: 1.125rem;
    display: grid;
    gap: 0.25rem;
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
