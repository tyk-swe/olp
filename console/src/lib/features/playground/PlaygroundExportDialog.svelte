<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import CodeExportDialog, { type ExportLanguage } from '#lib/components/CodeExportDialog.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { nativeObject } from '#lib/nativeJson.js';
  import type { PlaygroundImageAttachment, PlaygroundMessage } from './api';
  import { generateCodeSnippet, type CodeExportInput, type PromptReferenceExport } from './codeExport';
  import { nativeOperationRequest } from './nativeOperation';
  import type { PlaygroundState } from './playgroundState.svelte';
  import { parseNativeValue } from './publicGateway';
  import {
    composeMessages,
    parseMaxOutputTokens,
    parseResponseSchema,
    parseRoutingPreferences,
    parseTemperature,
    parseTools,
    parseTopP
  } from './validation';

  let { playground, onClose }: { playground: PlaygroundState; onClose: () => void } = $props();

  type PromptExportMode = 'expanded' | 'reference';
  type PromptTarget = 'revision' | 'staging' | 'production';

  let language = $state<ExportLanguage>('curl');
  let selectedLaneIndex = $state('0');
  let promptExportMode = $state<PromptExportMode>('expanded');
  let promptTarget = $state<PromptTarget>('revision');

  const promptExportModes = [
    { value: 'expanded', label: 'Expanded messages' },
    { value: 'reference', label: 'Published prompt (olp_prompt)' }
  ];

  const isCompare = $derived(playground.viewMode === 'compare');
  const publishedPrompt = $derived(
    playground.composer !== 'advanced' ? (playground.promptLibrary?.publishedPrompt ?? null) : null
  );
  const effectivePromptExportMode = $derived<PromptExportMode>(publishedPrompt ? promptExportMode : 'expanded');
  const promptTargetOptions = $derived(
    publishedPrompt
      ? [
          { value: 'revision', label: `Revision (${publishedPrompt.revisionId.slice(0, 8)})` },
          { value: 'staging', label: 'Label: staging' },
          { value: 'production', label: 'Label: production' }
        ]
      : []
  );

  const promptReference = $derived.by<PromptReferenceExport | undefined>(() => {
    if (effectivePromptExportMode !== 'reference' || !publishedPrompt) return undefined;
    const variables = playground.promptLibrary?.exportVariableValues() ?? {};
    return {
      id: publishedPrompt.id,
      ...(promptTarget === 'staging' || promptTarget === 'production'
        ? { label: promptTarget }
        : { revisionId: publishedPrompt.revisionId }),
      ...(Object.keys(variables).length > 0 ? { variables } : {})
    };
  });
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

  function buildGenerationSnippet(options: {
    model: string;
    history: PlaygroundMessage[];
    prompt: string;
    attachments?: PlaygroundImageAttachment[];
    stream: boolean;
    extra?: Partial<CodeExportInput>;
  }): string {
    const temp = parseTemperature(playground.temperature);
    const topP = parseTopP(playground.topP);
    const maxTokens = parseMaxOutputTokens(playground.maxOutputTokens);
    const rawMessages = composeMessages(options.history, options.prompt, options.attachments);
    const messages = playground.promptLibrary ? playground.promptLibrary.renderMessages(rawMessages) : rawMessages;
    const system = playground.promptLibrary
      ? playground.promptLibrary.renderText(playground.systemPrompt)
      : playground.systemPrompt;

    return generateCodeSnippet(language, {
      model: options.model,
      surface: playground.surface,
      system,
      messages,
      temperature: temp.ok ? temp.value : undefined,
      topP: topP.ok ? topP.value : undefined,
      maxOutputTokens: maxTokens.ok ? maxTokens.value : undefined,
      stream: options.stream,
      promptReference,
      ...options.extra
    });
  }

  const exportResult = $derived.by(() => {
    const warnings: string[] = [];

    if (isCompare) {
      return {
        warnings,
        snippet: buildGenerationSnippet({
          model: activeLane?.model.trim() ?? '',
          history: activeLane?.messages ?? [],
          prompt: playground.compare.followUpInput.trim(),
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
      playground.mode === 'structured' && (playground.responseFormat ?? 'json_schema') === 'json_schema'
        ? parseResponseSchema(playground.schemaJson)
        : ({ ok: true, value: undefined } as const);
    if (!responseSchema.ok) {
      warnings.push(`JSON Schema: ${responseSchema.error}`);
    }

    return {
      warnings,
      snippet: buildGenerationSnippet({
        model,
        history: playground.messages,
        prompt: playground.input,
        attachments: playground.inputAttachments,
        stream: playground.streamEnabled,
        extra: {
          composer: 'basic',
          operation: 'generation',
          tools: tools.ok ? tools.value : undefined,
          responseSchema: responseSchema.ok ? responseSchema.value : undefined,
          routing: routing.ok ? routing.value : undefined
        }
      })
    };
  });

  const snippet = $derived(exportResult.snippet);
  const warnings = $derived(exportResult.warnings);
</script>

{#snippet compareControls()}
  <SelectField label="Route lane" bind:value={selectedLaneIndex} options={laneOptions} />
{/snippet}

{#snippet exportNotice()}
  {#if publishedPrompt}
    <div class="prompt-controls" data-testid="export-prompt-controls">
      <SegmentedRadioGroup
        label="Prompt format"
        name="playground-export-prompt-mode"
        value={effectivePromptExportMode}
        items={promptExportModes}
        onChange={(value) => {
          if (value === 'expanded' || value === 'reference') promptExportMode = value;
        }}
      />
      {#if effectivePromptExportMode === 'reference'}
        <SelectField label="Prompt target" bind:value={promptTarget} options={promptTargetOptions} />
      {/if}
    </div>
  {/if}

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
{/snippet}

<CodeExportDialog
  description="Copy a runnable snippet targeting the active route slug and client surface."
  languageGroupName="playground-export-language"
  bind:language
  {snippet}
  badges={[targetBadge]}
  controls={isCompare && laneOptions.length > 1 ? compareControls : undefined}
  notice={publishedPrompt || warnings.length > 0 ? exportNotice : undefined}
  {onClose}
/>

<style>
  .prompt-controls {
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
</style>
