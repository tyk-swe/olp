<script lang="ts">
  import { resolve } from '$app/paths';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import RoutingPreferencesForm from '#lib/features/routes/routing/RoutingPreferencesForm.svelte';
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import TruncatedValue from '#lib/components/TruncatedValue.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import PlaygroundDryRun from './PlaygroundDryRun.svelte';
  import PlaygroundPromptBar from './PlaygroundPromptBar.svelte';
  import PlaygroundRoutesStatus from './PlaygroundRoutesStatus.svelte';
  import PlaygroundVariablesPanel from './PlaygroundVariablesPanel.svelte';
  import PublicKeyField from './PublicKeyField.svelte';
  import { translationFormats } from './audioTranslation';
  import {
    IMAGE_FILE_ACCEPT,
    MAX_IMAGE_ATTACHMENTS_PER_MESSAGE,
    formatAttachmentLabel,
    readImageFile,
    validateImageUrl
  } from './imageAttachments';
  import { nativeDialects } from './nativeOperation';
  import { playgroundTemplates } from '#lib/requestTemplates.js';
  import { focusAfterRemoval, handoffFocusOnUnmount, restoreFocusAfterUnmount } from '#lib/a11y/focusHandoff.js';
  import { isJsonObject, parseJson } from '#lib/editing/json.js';
  import { errorMessage } from '#lib/management/http.js';
  import { isApplePlatform } from '#lib/platform.js';
  import type { PlaygroundState, PlaygroundValidationField } from './playgroundState.svelte';
  import { parseTools, type ResponseFormatMode, type ToolChoiceSelection } from './validation';

  let { playground }: { playground: PlaygroundState } = $props();
  const id = $props.id();
  const validationErrorId = `${id}-validation-error`;
  const toolBuilderId = `${id}-tool-builder`;
  const imageUrlEntryId = `${id}-image-url-entry`;

  function errorIdFor(field: PlaygroundValidationField): string | undefined {
    return playground.validationError && playground.validationField === field ? validationErrorId : undefined;
  }

  const surfaceLocked = $derived(
    (playground.composer === 'advanced' &&
      playground.operation !== 'generation' &&
      playground.operation !== 'token_count') ||
      (playground.strictSelected && playground.activeOperation === 'generation')
  );
  const inspectionSurface = $derived(playground.plan.inspection.surface);
  const clientSurface = $derived(playground.plan.kind === 'native' ? inspectionSurface : playground.surface);
  const needsPublicKey = $derived(
    playground.plan.kind === 'strict' || playground.plan.kind === 'native' || playground.plan.kind === 'audio'
  );
  const nativeDialectOptions = $derived(
    playground.plan.kind === 'native' ? nativeDialects(playground.plan.operation) : []
  );
  const operations = [
    { value: 'generation', label: 'Generation' },
    { value: 'decision', label: 'Decisions' },
    { value: 'ocr', label: 'OCR' },
    { value: 'search', label: 'Web search' },
    { value: 'token_count', label: 'Token count' },
    { value: 'embeddings', label: 'Embeddings' },
    { value: 'moderation', label: 'Moderation' },
    { value: 'rerank', label: 'Rerank' },
    { value: 'classification', label: 'Classification' },
    { value: 'scoring', label: 'Scoring' },
    { value: 'translation', label: 'Audio translation' }
  ];
  const surfaceLabels: Partial<Record<PlaygroundState['plan']['inspection']['surface'], string>> = {
    openai: 'OpenAI',
    anthropic: 'Anthropic',
    gemini: 'Gemini'
  };
  const composerModes = [
    { value: 'basic', label: 'Basic' },
    { value: 'advanced', label: 'Advanced' }
  ];
  const modes = [
    { value: 'text', label: 'Text' },
    { value: 'tools', label: 'Tools' },
    { value: 'structured', label: 'Structured output' }
  ];
  type StructuredResponseFormat = Exclude<ResponseFormatMode, 'text'>;
  const responseFormatOptions: Array<{ value: StructuredResponseFormat; label: string }> = [
    { value: 'json_schema', label: 'JSON schema' },
    { value: 'json_object', label: 'JSON object' }
  ];
  const defaultNewToolSchema = '{\n  "type": "object",\n  "properties": {},\n  "required": []\n}';
  const toolSources = [
    { value: 'inline', label: 'Inline JSON' },
    { value: 'toolsets', label: 'Published toolsets' },
    { value: 'mcp_servers', label: 'MCP servers' }
  ];
  const toolExecutionModes = [
    { value: 'validate', label: 'Validate' },
    { value: 'live', label: 'Live' }
  ];
  const publishedToolsets = $derived(
    (playground.toolsets?.data ?? []).filter((item) => !item.retired && Boolean(item.revision_id))
  );
  const availableMcpServers = $derived((playground.mcpServers?.data ?? []).filter((server) => server.enabled));
  const selectedGrantServers = $derived(
    availableMcpServers.filter(
      (server) => playground.selectedMcpServerIds.includes(server.id) && Boolean(server.oauth || server.delegation)
    )
  );
  const isMac = isApplePlatform();

  const running = $derived(playground.running);
  const parsedTools = $derived(playground.parsedTools ?? []);
  const activeModelParamCount = $derived(
    [playground.temperature, playground.topP, playground.maxOutputTokens].filter((value) => Boolean(value.trim()))
      .length
  );
  const modelParamsHasError = $derived(
    Boolean(
      playground.validationError &&
      (playground.validationField === 'temperature' ||
        playground.validationField === 'topP' ||
        playground.validationField === 'maxOutputTokens')
    )
  );
  const toolsJsonHasError = $derived(
    !parseTools(playground.toolsJson).ok ||
      Boolean(playground.validationError && playground.validationField === 'toolsJson')
  );
  const effectiveStructuredFormat = $derived<StructuredResponseFormat>(
    playground.responseFormat === 'json_object' ? 'json_object' : 'json_schema'
  );
  $effect(() => {
    if (playground.mode === 'structured' && (!playground.responseFormat || playground.responseFormat === 'text')) {
      playground.responseFormat = 'json_schema';
    }
  });
  const toolChoiceOptions = $derived([
    { value: 'auto', label: 'Auto (model decides)' },
    { value: 'none', label: 'None (disable tool calls)' },
    { value: 'required', label: 'Required (must call a tool)' },
    ...parsedTools.map((tool) => ({ value: `tool:${tool.name}`, label: `Function: ${tool.name}` }))
  ]);
  let composerEl = $state<HTMLFormElement>();
  let wildcardSuffixInputEl = $state<HTMLInputElement>();
  let threadListEl = $state<HTMLDivElement>();
  let toolListEl = $state<HTMLDivElement>();
  let promptFileInputEl = $state<HTMLInputElement>();
  let turnFileInputEl = $state<HTMLInputElement>();
  let activeTurnAttachIndex = $state<number | null>(null);
  let draggingPromptFiles = $state(false);
  let urlEntryOpen = $state(false);
  let imageUrlDraft = $state('');
  let imageUrlError = $state('');
  let toolBuilderOpen = $state(false);
  let newToolName = $state('');
  let newToolDescription = $state('');
  let newToolSchema = $state(defaultNewToolSchema);
  let newToolError = $state('');

  function promptTextarea() {
    return composerEl?.querySelector<HTMLTextAreaElement>('textarea[data-prompt-input]');
  }

  async function attachFiles(files: readonly File[], turnIndex: number | null) {
    if (files.length === 0) return;
    playground.attachmentError = '';
    const existingCount =
      turnIndex === null
        ? playground.inputAttachments.length
        : (playground.messages[turnIndex]?.attachments?.length ?? 0);
    if (existingCount + files.length > MAX_IMAGE_ATTACHMENTS_PER_MESSAGE) {
      playground.attachmentError = `At most ${MAX_IMAGE_ATTACHMENTS_PER_MESSAGE} images are allowed per message.`;
      return;
    }
    const readResults = await Promise.all(files.map((file) => readImageFile(file)));
    const firstError = readResults.find((res) => !res.ok);
    if (firstError && !firstError.ok) {
      playground.attachmentError = firstError.error;
      return;
    }
    const attachments = readResults.flatMap((res) => (res.ok ? [res.value] : []));
    if (turnIndex === null) {
      playground.addInputAttachments(attachments);
    } else {
      playground.addMessageAttachments(turnIndex, attachments);
    }
  }

  async function handlePromptFileChange(event: Event) {
    const input = event.currentTarget as HTMLInputElement;
    const files = Array.from(input.files ?? []);
    input.value = '';
    await attachFiles(files, null);
  }

  async function handleTurnFileChange(event: Event) {
    const input = event.currentTarget as HTMLInputElement;
    const files = Array.from(input.files ?? []);
    const targetIndex = activeTurnAttachIndex;
    activeTurnAttachIndex = null;
    input.value = '';
    if (targetIndex === null) return;
    await attachFiles(files, targetIndex);
  }

  function openTurnFilePicker(index: number) {
    activeTurnAttachIndex = index;
    turnFileInputEl?.click();
  }

  function clipboardFiles(event: ClipboardEvent): File[] {
    const dt = event.clipboardData;
    if (!dt) return [];
    const directFiles = Array.from(dt.files ?? []);
    if (directFiles.length > 0) return directFiles;
    const itemFiles: File[] = [];
    for (const item of Array.from(dt.items ?? [])) {
      if (item.kind === 'file') {
        const file = item.getAsFile();
        if (file) itemFiles.push(file);
      }
    }
    return itemFiles;
  }

  function handlePaste(event: ClipboardEvent, turnIndex: number | null) {
    const files = clipboardFiles(event);
    if (files.length === 0) return;
    event.preventDefault();
    void attachFiles(files, turnIndex);
  }

  function handlePromptDragOver(event: DragEvent) {
    if (!event.dataTransfer?.types?.includes('Files')) return;
    event.preventDefault();
    draggingPromptFiles = true;
  }

  function handlePromptDragLeave(event: DragEvent) {
    const current = event.currentTarget as HTMLElement | null;
    const related = event.relatedTarget as Node | null;
    if (current && related && current.contains(related)) return;
    draggingPromptFiles = false;
  }

  function handlePromptDrop(event: DragEvent) {
    draggingPromptFiles = false;
    const files = Array.from(event.dataTransfer?.files ?? []);
    if (files.length === 0) return;
    event.preventDefault();
    void attachFiles(files, null);
  }

  function addImageUrl() {
    imageUrlError = '';
    const parsed = validateImageUrl(imageUrlDraft);
    if (!parsed.ok) {
      imageUrlError = parsed.error;
      return;
    }
    if (playground.addInputAttachments([parsed.value])) {
      imageUrlDraft = '';
      urlEntryOpen = false;
    }
  }

  function handleImageUrlKeydown(event: KeyboardEvent) {
    if (event.key === 'Enter') {
      event.preventDefault();
      addImageUrl();
    } else if (event.key === 'Escape') {
      event.preventDefault();
      urlEntryOpen = false;
      imageUrlError = '';
    }
  }

  function clearThread(origin?: Element | null) {
    playground.clearThread();
    void restoreFocusAfterUnmount(promptTextarea, { origin, preventScroll: true });
  }

  function removeTurn(index: number, origin?: Element | null) {
    playground.removeMessage(index);
    void focusAfterRemoval({
      index,
      origin,
      getItems: () => threadListEl?.querySelectorAll<HTMLButtonElement>('[data-remove-turn]'),
      fallback: promptTextarea
    });
  }

  function removeTurnImage(turnIndex: number, attachmentIndex: number, origin?: Element | null) {
    playground.removeMessageAttachment(turnIndex, attachmentIndex);
    void focusAfterRemoval({
      index: attachmentIndex,
      origin,
      container: () => composerEl,
      getItems: () => threadListEl?.querySelectorAll<HTMLButtonElement>(`[data-remove-turn-image="${turnIndex}"]`),
      fallback: [
        () => threadListEl?.querySelector<HTMLButtonElement>(`[data-attach-turn-image="${turnIndex}"]`),
        promptTextarea
      ]
    });
  }

  function removePromptImage(attachmentIndex: number, origin?: Element | null) {
    playground.removeInputAttachment(attachmentIndex);
    void focusAfterRemoval({
      index: attachmentIndex,
      origin,
      container: () => composerEl,
      getItems: () => composerEl?.querySelectorAll<HTMLButtonElement>('[data-remove-prompt-image]'),
      fallback: [() => composerEl?.querySelector<HTMLButtonElement>('[data-attach-prompt-image]'), promptTextarea]
    });
  }

  function saveNewTool() {
    newToolError = '';
    const name = newToolName.trim();
    if (!name) {
      newToolError = 'Enter a tool name.';
      return;
    }
    const parsedSchema = parseJson(newToolSchema.trim() || '{}');
    if (!parsedSchema.ok || !isJsonObject(parsedSchema.value)) {
      newToolError = 'Parameters schema must be a valid JSON object.';
      return;
    }
    const description = newToolDescription.trim();
    const added = playground.addTool?.({
      name,
      ...(description ? { description } : {}),
      input_schema: parsedSchema.value
    });
    if (!added) {
      newToolError = 'Fix invalid Tools JSON before adding a tool.';
      return;
    }
    newToolName = '';
    newToolDescription = '';
    newToolSchema = defaultNewToolSchema;
    toolBuilderOpen = false;
  }

  function removeConfiguredTool(index: number, origin?: Element | null) {
    playground.removeTool?.(index);
    void focusAfterRemoval({
      index,
      origin,
      getItems: () => toolListEl?.querySelectorAll<HTMLButtonElement>('[data-remove-tool]'),
      fallback: () => composerEl?.querySelector<HTMLButtonElement>('[data-add-tool]')
    });
  }

  function submitShortcut(event: KeyboardEvent) {
    if (event.key !== 'Enter' || !(event.metaKey || event.ctrlKey)) return;
    event.preventDefault();
    if (running || Boolean(playground.plan.submissionError)) return;
    (event.currentTarget as HTMLTextAreaElement).form?.requestSubmit();
  }

  async function handleSubmit(event: SubmitEvent) {
    await playground.submit(event);
    if (playground.validationField === 'wildcardSuffix') {
      wildcardSuffixInputEl?.focus();
    }
  }
</script>

<form class="card composer" onsubmit={handleSubmit} bind:this={composerEl}>
  <div class="composer-body stack">
    <SegmentedRadioGroup
      label="Composer"
      name="playground-composer"
      value={playground.composer}
      items={composerModes}
      onChange={(value) => {
        if (value === 'basic' || value === 'advanced') playground.composer = value;
      }}
    />
    {#if playground.composer === 'advanced'}
      <div class="route-grid">
        <SelectField
          label="Operation"
          id="playground-operation"
          bind:value={playground.operation}
          options={operations}
          error={!playground.operationKnown ? 'The selected route does not offer this operation.' : undefined}
          externalErrorId={errorIdFor('operation')}
        />
        <SelectField
          label="Template"
          value={playground.templateKey}
          hint="Loads a raw request template. Static templates do not execute tools; attach MCP servers or published toolsets in Basic → Tools to run tools."
          options={playgroundTemplates.map((template) => ({ value: template.key, label: template.label }))}
          onchange={(event) => playground.applyTemplate(event.currentTarget.value)}
        />
      </div>
    {:else}
      <SegmentedRadioGroup
        label="Test mode"
        name="playground-mode"
        value={playground.mode}
        items={modes}
        onChange={(value) => {
          if (value === 'text' || value === 'tools' || value === 'structured') {
            playground.mode = value;
            if (value === 'structured' && (!playground.responseFormat || playground.responseFormat === 'text')) {
              playground.responseFormat = 'json_schema';
            }
          }
        }}
      />
    {/if}
    <div class="route-grid">
      <div class="form-field">
        <div class="label-row">
          <label for="playground-model">Route slug</label>
          {#if playground.strictSelected}<StatusBadge label="Strict" class="strict-badge" />{/if}
        </div>
        <input
          id="playground-model"
          bind:value={playground.model}
          oninput={() => playground.clearBoundWildcard?.()}
          list="playground-routes"
          autocomplete="off"
          placeholder="support-chat"
          aria-invalid={errorIdFor('model') ? 'true' : undefined}
          aria-describedby={errorIdFor('model') ? `route-status ${validationErrorId}` : 'route-status'}
        />
        <datalist id="playground-routes">
          {#each playground.routes.data ?? [] as route (route.id)}
            <option value={route.slug}></option>
          {/each}
        </datalist>
        <div id="route-status">
          <PlaygroundRoutesStatus routes={playground.routes} />
        </div>
      </div>
      <SelectField
        label="Client surface"
        bind:value={
          () => clientSurface,
          (surface: PlaygroundState['plan']['inspection']['surface']) => {
            if (surface !== 'native' && surface !== 'bedrock') playground.surface = surface;
          }
        }
        disabled={surfaceLocked}
        options={Object.entries(surfaceLabels).map(([value, label]) => ({ value, label }))}
      >
        {#if clientSurface === 'native'}<option value="native">Native</option>{/if}
      </SelectField>
    </div>
    {#if playground.wildcardRoute}
      <div class="wildcard-suffix-panel" data-testid="wildcard-suffix-picker">
        <div class="wildcard-suffix-head">
          <label for="playground-wildcard-suffix">Model suffix</label>
          <span class="wildcard-matched-route">Matches <code>{playground.wildcardRoute.slug}</code></span>
        </div>
        <div class="wildcard-suffix-input-row">
          <span class="wildcard-prefix" aria-hidden="true">{playground.wildcardPrefix}</span>
          <input
            id="playground-wildcard-suffix"
            bind:this={wildcardSuffixInputEl}
            value={playground.wildcardSuffix}
            oninput={(event) => playground.setWildcardSuffix(event.currentTarget.value)}
            list={playground.wildcardSuffixSuggestions.length ? `${id}-wildcard-suffixes` : undefined}
            autocomplete="off"
            placeholder={playground.wildcardSuffixSuggestions[0] ?? 'gpt-4o'}
            aria-invalid={errorIdFor('wildcardSuffix') ? 'true' : undefined}
            aria-describedby={errorIdFor('wildcardSuffix')
              ? `${id}-wildcard-hint ${validationErrorId}`
              : `${id}-wildcard-hint`}
          />
          {#if playground.wildcardSuffixSuggestions.length > 0}
            <datalist id={`${id}-wildcard-suffixes`}>
              {#each playground.wildcardSuffixSuggestions as suggestion (suggestion)}
                <option value={suggestion}></option>
              {/each}
            </datalist>
          {/if}
        </div>
        {#if playground.wildcardSuffixSuggestions.length > 0}
          <div class="wildcard-suggestions" role="group" aria-label="Target model suggestions">
            {#each playground.wildcardSuffixSuggestions as suggestion (suggestion)}
              <Button
                small
                variant={playground.wildcardSuffix === suggestion ? 'primary' : 'secondary'}
                aria-pressed={playground.wildcardSuffix === suggestion}
                onclick={() => playground.setWildcardSuffix(suggestion)}
              >
                {suggestion}
              </Button>
            {/each}
          </div>
        {/if}
        <small id={`${id}-wildcard-hint`} class="wildcard-hint">
          {#if playground.selectedRoute}
            Sending <code>{playground.model.trim()}</code>
          {:else}
            Pick a target model or type a suffix to expand <code>{playground.wildcardRoute.slug}</code>.
          {/if}
        </small>
        {#if playground.validationError && playground.validationField === 'wildcardSuffix'}
          <FieldError id={validationErrorId} message={playground.validationError} />
        {/if}
      </div>
    {/if}
    {#if needsPublicKey}
      <div class="public-gateway-panel stack">
        {#if playground.plan.kind === 'native'}
          <SelectField
            label="Registered native dialect"
            externalErrorId={errorIdFor('nativeDialect')}
            bind:value={
              () => (playground.plan.kind === 'native' ? playground.plan.dialect : playground.nativeDialect),
              (value: string) => {
                playground.nativeDialect = value;
              }
            }
            options={nativeDialectOptions.map((option) => ({ value: option, label: option }))}
          />
        {/if}
        <PublicKeyField
          label={playground.plan.kind === 'strict'
            ? 'Inference API key with provider-state permission'
            : 'Inference API key'}
          help="Held only in this tab."
          externalErrorId={errorIdFor('publicApiKey')}
          bind:value={playground.publicApiKey}
        />
        <small class="gateway-warning" role="status">
          {#if playground.plan.kind === 'strict' && playground.composer === 'advanced'}
            Billed when run on the public gateway. Model in request JSON must be empty or match
            <code>{playground.model.trim() || 'the selected route'}</code>.
          {:else if playground.plan.kind === 'strict'}
            Billed when run on the public gateway.
          {:else if playground.plan.kind === 'native' && playground.plan.operation === 'embeddings'}
            Billed when run on the public native gateway. Preserves raw native embedding vectors.
          {:else if playground.plan.kind === 'native'}
            Billed when run on the public native gateway.
          {:else}
            Billed when run on the public gateway. Blank fields use provider defaults.
          {/if}
        </small>
      </div>
    {/if}

    {#if playground.plan.kind === 'audio'}
      <div class="form-field">
        <label for="translation-file">Audio file</label>
        <input
          id="translation-file"
          type="file"
          accept="audio/*,.mp4,.webm"
          bind:files={playground.audioFiles}
          aria-invalid={errorIdFor('audioFile') ? 'true' : undefined}
          aria-describedby={errorIdFor('audioFile')}
        />
      </div>
      <TextareaField
        label="English prompt (optional)"
        bind:value={playground.audioPrompt}
        rows={3}
        onkeydown={submitShortcut}
      />
      <div class="route-grid">
        <InputField
          label="Temperature (optional)"
          type="text"
          inputmode="decimal"
          bind:value={playground.audioTemperature}
          placeholder="Provider default"
          hint="0–1"
        />
        <SelectField
          label="Response format"
          bind:value={playground.audioFormat}
          options={translationFormats.map((item) => ({ value: item, label: item }))}
        />
      </div>
    {:else if playground.composer === 'basic'}
      {#if playground.promptLibrary}
        <PlaygroundPromptBar promptLibrary={playground.promptLibrary} disabled={running} />
      {/if}
      <Advanced label="System prompt" open={Boolean(playground.systemPrompt.trim())}>
        <TextareaField
          label="System instructions"
          bind:value={playground.systemPrompt}
          rows={3}
          placeholder="Optional system prompt sent before the conversation…"
        />
      </Advanced>
      {#if playground.promptLibrary}
        <PlaygroundVariablesPanel promptLibrary={playground.promptLibrary} disabled={running} />
      {/if}
      <Advanced label="Model parameters" defer={false} open={modelParamsHasError}>
        {#snippet badge()}
          {#if activeModelParamCount > 0}
            <StatusBadge label={`${activeModelParamCount} active`} />
          {/if}
        {/snippet}
        <div class="params-grid">
          <InputField
            label="Temperature"
            bind:value={playground.temperature}
            inputmode="decimal"
            autocomplete="off"
            placeholder="Provider default"
            hint="0–2"
            externalErrorId={errorIdFor('temperature')}
          />
          <InputField
            label="Top P"
            bind:value={playground.topP}
            inputmode="decimal"
            autocomplete="off"
            placeholder="Provider default"
            hint="0–1"
            externalErrorId={errorIdFor('topP')}
          />
          <InputField
            label="Max output tokens"
            bind:value={playground.maxOutputTokens}
            inputmode="numeric"
            autocomplete="off"
            placeholder="Provider default"
            hint="1–1048576"
            externalErrorId={errorIdFor('maxOutputTokens')}
          />
        </div>
      </Advanced>
      {#if playground.messages.length > 0}
        <div class="thread-section">
          <div class="thread-head">
            <span class="thread-title">Conversation thread ({playground.messages.length})</span>
            <div class="thread-actions">
              <Button small onclick={() => playground.appendMessage('user', '')}>
                <NavIcon name="plus" size={13} />
                Add turn
              </Button>
              <Button small variant="quiet" onclick={(event) => clearThread(event.currentTarget)}>Clear thread</Button>
            </div>
          </div>
          <div class="thread-list" bind:this={threadListEl}>
            {#each playground.messages as msg, index (index)}
              <div class="thread-item" data-testid={`thread-turn-${index}`}>
                <div class="thread-item-head">
                  <SelectField
                    inline
                    label={`Turn ${index + 1} role`}
                    value={msg.role}
                    options={[
                      { value: 'user', label: 'User' },
                      { value: 'assistant', label: 'Assistant' },
                      { value: 'tool', label: 'Tool' }
                    ]}
                    onchange={(event) => {
                      const role = event.currentTarget.value;
                      if (role === 'user' || role === 'assistant' || role === 'system' || role === 'tool') {
                        playground.updateMessage(index, { role });
                      }
                    }}
                  />
                  <div class="thread-item-actions">
                    {#if msg.role === 'user'}
                      <Button
                        variant="quiet"
                        small
                        data-attach-turn-image={index}
                        disabled={(msg.attachments?.length ?? 0) >= MAX_IMAGE_ATTACHMENTS_PER_MESSAGE}
                        aria-label={`Attach image to turn ${index + 1}`}
                        onclick={() => openTurnFilePicker(index)}
                      >
                        <NavIcon name="image" size={13} />
                        Image
                      </Button>
                    {/if}
                    <Button
                      variant="quiet"
                      icon
                      small
                      data-remove-turn
                      aria-label={`Remove turn ${index + 1}`}
                      onclick={(event) => removeTurn(index, event.currentTarget)}
                    >
                      <NavIcon name="close" size={14} />
                    </Button>
                  </div>
                </div>
                {#if msg.role === 'tool'}
                  <InputField
                    label={`Turn ${index + 1} tool call ID`}
                    value={msg.tool_call_id ?? ''}
                    oninput={(event) => playground.updateMessage(index, { tool_call_id: event.currentTarget.value })}
                    placeholder="call_123"
                    class="mono"
                  />
                {/if}
                {#if msg.role === 'assistant' && msg.tool_calls?.length}
                  <div class="turn-tool-calls" data-testid={`turn-${index}-tool-calls`}>
                    {#each msg.tool_calls as call (call.id)}
                      <div class="turn-tool-call">
                        <span class="mono turn-tool-call-name">{call.name}</span>
                        <span class="mono turn-tool-call-id">{call.id}</span>
                        <code class="turn-tool-call-args">{call.arguments}</code>
                      </div>
                    {/each}
                  </div>
                {/if}
                <TextareaField
                  inline
                  label={`Turn ${index + 1} content`}
                  rows={2}
                  value={msg.content}
                  oninput={(event) => playground.updateMessage(index, { content: event.currentTarget.value })}
                  onpaste={msg.role === 'user' ? (event) => handlePaste(event, index) : undefined}
                  placeholder={msg.role === 'tool' ? 'Tool result content…' : 'Turn message content…'}
                />
                {#if msg.attachments?.length}
                  <div class="attachment-strip" data-testid={`turn-${index}-attachments`}>
                    {#each msg.attachments as att, attIndex (`${att.url}-${attIndex}`)}
                      <div class="attachment-chip">
                        <img class="attachment-thumb" src={att.url} alt={formatAttachmentLabel(att)} />
                        <TruncatedValue
                          class="attachment-name"
                          value={formatAttachmentLabel(att)}
                          label="Image name"
                          ellipsis
                          copyable={false}
                        />
                        <Button
                          variant="quiet"
                          icon
                          small
                          data-remove-turn-image={index}
                          aria-label={`Remove turn ${index + 1} image ${attIndex + 1}`}
                          onclick={(event) => removeTurnImage(index, attIndex, event.currentTarget)}
                        >
                          <NavIcon name="close" size={12} />
                        </Button>
                      </div>
                    {/each}
                  </div>
                {/if}
              </div>
            {/each}
          </div>
          <input
            bind:this={turnFileInputEl}
            type="file"
            accept={IMAGE_FILE_ACCEPT}
            multiple
            hidden
            onchange={handleTurnFileChange}
          />
        </div>
      {/if}
      <div
        class="prompt-dropzone"
        class:dragging={draggingPromptFiles}
        role="region"
        aria-label="Prompt and image attachments"
        ondragover={handlePromptDragOver}
        ondragleave={handlePromptDragLeave}
        ondrop={handlePromptDrop}
      >
        <TextareaField
          label={playground.messages.length > 0 ? 'Follow-up prompt' : 'Prompt'}
          data-prompt-input
          bind:value={playground.input}
          rows={playground.messages.length > 0 ? 4 : 9}
          onkeydown={submitShortcut}
          onpaste={(event) => handlePaste(event, null)}
          placeholder={playground.messages.length > 0
            ? 'Send a follow-up turn or paste/drop images…'
            : 'Ask the model something, or paste/drop PNG, JPEG, GIF, or WebP images…'}
          externalErrorId={errorIdFor('input')}
        />
        <div class="attachment-toolbar">
          <input
            bind:this={promptFileInputEl}
            id={`${id}-image-upload`}
            type="file"
            accept={IMAGE_FILE_ACCEPT}
            multiple
            hidden
            data-testid="prompt-image-file-input"
            onchange={handlePromptFileChange}
          />
          <Button
            small
            data-attach-prompt-image
            disabled={playground.inputAttachments.length >= MAX_IMAGE_ATTACHMENTS_PER_MESSAGE}
            onclick={() => promptFileInputEl?.click()}
          >
            <NavIcon name="image" size={14} />
            Attach images
          </Button>
          <Button
            small
            variant="quiet"
            data-add-image-url
            aria-expanded={urlEntryOpen}
            aria-controls={urlEntryOpen ? imageUrlEntryId : undefined}
            disabled={playground.inputAttachments.length >= MAX_IMAGE_ATTACHMENTS_PER_MESSAGE}
            onclick={() => {
              urlEntryOpen = !urlEntryOpen;
              imageUrlError = '';
            }}
          >
            <NavIcon name="link" size={14} />
            Add image URL
          </Button>
          <small class="attachment-hint">
            PNG, JPEG, GIF, WebP · {playground.inputAttachments.length}/{MAX_IMAGE_ATTACHMENTS_PER_MESSAGE} · max 10 MiB
          </small>
        </div>
        {#if urlEntryOpen}
          <div
            id={imageUrlEntryId}
            class="url-entry-row"
            data-testid="image-url-entry"
            use:handoffFocusOnUnmount={{
              container: () => composerEl,
              target: ['[data-add-image-url]', promptTextarea]
            }}
          >
            <div class="url-input-wrap">
              <InputField
                label="Image URL"
                type="url"
                bind:value={imageUrlDraft}
                placeholder="https://example.com/screenshot.png"
                error={imageUrlError || undefined}
                onkeydown={handleImageUrlKeydown}
              />
            </div>
            <div class="url-entry-actions">
              <Button small onclick={addImageUrl}>Add</Button>
              <Button
                small
                variant="quiet"
                onclick={() => {
                  urlEntryOpen = false;
                  imageUrlError = '';
                }}
              >
                Cancel
              </Button>
            </div>
          </div>
        {/if}
        {#if playground.inputAttachments.length > 0}
          <div class="attachment-strip" data-testid="prompt-attachments">
            {#each playground.inputAttachments as att, attIndex (`${att.url}-${attIndex}`)}
              <div class="attachment-chip" data-testid={`prompt-attachment-${attIndex}`}>
                <img class="attachment-thumb" src={att.url} alt={formatAttachmentLabel(att)} />
                <TruncatedValue
                  class="attachment-name"
                  value={formatAttachmentLabel(att)}
                  label="Image name"
                  ellipsis
                  copyable={false}
                />
                <Button
                  variant="quiet"
                  icon
                  small
                  data-remove-prompt-image
                  aria-label={`Remove image ${attIndex + 1}`}
                  onclick={(event) => removePromptImage(attIndex, event.currentTarget)}
                >
                  <NavIcon name="close" size={12} />
                </Button>
              </div>
            {/each}
          </div>
        {/if}
        {#if playground.attachmentError}
          <FieldError id={`${id}-attachment-error`} message={playground.attachmentError} />
        {/if}
        {#if playground.hasExternalImageAttachments && playground.bedrockSelected}
          <small class="policy-note" role="status" data-testid="bedrock-url-guidance">
            Bedrock routes require inline uploaded image files rather than external image URLs. Upload the image
            directly to test against this route.
          </small>
        {:else if playground.hasExternalImageAttachments && playground.surface === 'gemini'}
          <small class="policy-note" role="status" data-testid="gemini-url-guidance">
            Gemini requires an explicit MIME type for images. Upload the image directly to send inline bytes with its
            MIME type.
          </small>
        {/if}
      </div>
      {#if playground.mode === 'tools'}
        <div class="tools-panel stack" data-testid="playground-tools-panel">
          {#if playground.plan.kind === 'composer'}
            <SegmentedRadioGroup
              label="Tools source"
              name="playground-tool-source"
              value={playground.toolSource}
              items={toolSources}
              onChange={(value) => {
                if (value === 'inline' || value === 'toolsets' || value === 'mcp_servers') {
                  playground.toolSource = value;
                }
              }}
            />
          {/if}
          {#if playground.plan.kind !== 'composer' || playground.toolSource === 'inline'}
            <div class="tools-builder-panel stack" data-testid="tools-builder">
              <div class="tools-builder-head">
                <SelectField
                  label="Tool choice"
                  bind:value={
                    () => playground.toolChoice ?? 'auto',
                    (value: string) => {
                      playground.toolChoice = value as ToolChoiceSelection;
                    }
                  }
                  options={toolChoiceOptions}
                  disabled={parsedTools.length === 0}
                  externalErrorId={errorIdFor('toolChoice')}
                />
                <div class="tools-builder-head-action">
                  <Button
                    small
                    data-add-tool
                    aria-expanded={toolBuilderOpen}
                    aria-controls={toolBuilderOpen ? toolBuilderId : undefined}
                    onclick={() => {
                      toolBuilderOpen = !toolBuilderOpen;
                      newToolError = '';
                    }}
                  >
                    <NavIcon name="plus" size={13} />
                    Add tool
                  </Button>
                </div>
              </div>
              {#if parsedTools.length > 0}
                <div class="tool-list" bind:this={toolListEl} data-testid="configured-tools-list">
                  {#each parsedTools as tool, toolIndex (`${tool.name}-${toolIndex}`)}
                    <div class="tool-row" data-testid={`configured-tool-${toolIndex}`}>
                      <div class="tool-row-meta">
                        <strong class="mono">{tool.name}</strong>
                        {#if tool.description}
                          <small>{tool.description}</small>
                        {/if}
                      </div>
                      <Button
                        variant="quiet"
                        icon
                        small
                        data-remove-tool
                        aria-label={`Remove tool ${tool.name}`}
                        onclick={(event) => removeConfiguredTool(toolIndex, event.currentTarget)}
                      >
                        <NavIcon name="close" size={14} />
                      </Button>
                    </div>
                  {/each}
                </div>
              {/if}
              {#if toolBuilderOpen}
                <div
                  class="tool-builder-form stack"
                  data-testid="add-tool-form"
                  id={toolBuilderId}
                  use:handoffFocusOnUnmount={{
                    container: () => composerEl,
                    target: ['[data-add-tool]', promptTextarea]
                  }}
                >
                  <div class="route-grid">
                    <InputField label="Tool name" bind:value={newToolName} placeholder="lookup_order" class="mono" />
                    <InputField
                      label="Description (optional)"
                      bind:value={newToolDescription}
                      placeholder="Look up an order by ID"
                    />
                  </div>
                  <TextareaField
                    label="Parameters JSON schema"
                    bind:value={newToolSchema}
                    rows={5}
                    class="mono"
                    spellcheck="false"
                  />
                  {#if newToolError}
                    <FieldError id={`${id}-add-tool-error`} message={newToolError} />
                  {/if}
                  <div class="url-entry-actions">
                    <Button small variant="primary" onclick={saveNewTool}>Save tool</Button>
                    <Button
                      small
                      variant="quiet"
                      onclick={() => {
                        toolBuilderOpen = false;
                        newToolError = '';
                      }}
                    >
                      Cancel
                    </Button>
                  </div>
                </div>
              {/if}
              <Advanced label="Tools JSON" defer={false} open={toolsJsonHasError}>
                <TextareaField
                  label="Tools JSON"
                  bind:value={playground.toolsJson}
                  rows={12}
                  class="mono"
                  onkeydown={submitShortcut}
                  spellcheck="false"
                  hint="Static inline tool schemas are sent to the model without server-side execution."
                  externalErrorId={errorIdFor('toolsJson')}
                />
              </Advanced>
            </div>
          {:else}
            <div class="mcp-controls stack">
              {#if playground.toolSource === 'toolsets'}
                <div class="form-field" data-testid="playground-toolset-picker">
                  <span class="picker-label">Published toolsets</span>
                  <QueryView
                    query={playground.toolsets}
                    loading="Loading published toolsets…"
                    failure={errorMessage(playground.toolsets?.error, 'Published toolsets could not be loaded.')}
                    retryLabel="Retry toolsets"
                    compact
                  >
                    {#if publishedToolsets.length === 0}
                      <small class="helper-note" data-testid="empty-toolsets-hint">
                        No published toolsets are available in your projects. Publish a toolset under
                        <a href={resolve('agents/toolsets')}>Agents → Toolsets</a> first.
                      </small>
                    {:else}
                      <div class="mcp-checklist" role="group" aria-label="Published toolsets">
                        {#each publishedToolsets as item (item.id)}
                          <label class="mcp-option">
                            <input
                              type="checkbox"
                              checked={playground.selectedToolsetIds.includes(item.id)}
                              disabled={running}
                              onchange={() => playground.toggleToolset(item.id)}
                            />
                            <span class="mcp-option-name">{item.name}</span>
                            <StatusBadge tone="neutral" label="Toolset" />
                          </label>
                        {/each}
                      </div>
                    {/if}
                  </QueryView>
                </div>
              {:else}
                <div class="form-field" data-testid="playground-mcp-server-picker">
                  <span class="picker-label">Registered MCP servers</span>
                  <QueryView
                    query={playground.mcpServers}
                    loading="Loading registered MCP servers…"
                    failure={errorMessage(playground.mcpServers?.error, 'Registered MCP servers could not be loaded.')}
                    retryLabel="Retry MCP servers"
                    compact
                  >
                    {#if availableMcpServers.length === 0}
                      <small class="helper-note" data-testid="empty-mcp-servers-hint">
                        No enabled MCP servers are available in your projects. Register and certify a server under
                        <a href={resolve('mcp-servers')}>Agents → MCP servers</a> first.
                      </small>
                    {:else}
                      <div class="mcp-checklist" role="group" aria-label="Registered MCP servers">
                        {#each availableMcpServers as server (server.id)}
                          <label class="mcp-option">
                            <input
                              type="checkbox"
                              checked={playground.selectedMcpServerIds.includes(server.id)}
                              disabled={running}
                              onchange={() => playground.toggleMcpServer(server.id)}
                            />
                            <span class="mcp-option-name">{server.name}</span>
                            {#if server.oauth || server.delegation}
                              <StatusBadge tone="warning" label="Grant required" />
                            {:else}
                              <StatusBadge tone="neutral" label={server.transport === 'stdio' ? 'stdio' : 'HTTP'} />
                            {/if}
                          </label>
                        {/each}
                      </div>
                    {/if}
                  </QueryView>
                </div>
              {/if}

              <SegmentedRadioGroup
                label="Tool execution mode"
                name="playground-tool-execution-mode"
                value={playground.toolExecutionMode}
                items={toolExecutionModes}
                onChange={(value) => {
                  if (value === 'validate' || value === 'live') {
                    playground.toolExecutionMode = value;
                  }
                }}
              />
              {#if playground.toolExecutionMode === 'validate'}
                <small class="helper-note" data-testid="tool-mode-hint">
                  Validate mode checks model-generated arguments against certified JSON schemas without calling upstream
                  MCP servers.
                </small>
              {:else}
                <small class="helper-note" data-testid="tool-mode-hint">
                  Live mode requires project change permission, auto-executes read-only tools, and pauses for explicit
                  approval before running non-read-only tools.
                </small>
              {/if}
              {#if playground.toolExecutionMode === 'live' && selectedGrantServers.length > 0}
                <small class="policy-note grant-warning" role="status" data-testid="mcp-grant-warning">
                  Selected servers requiring personal OAuth or delegation grants ({selectedGrantServers
                    .map((server) => server.name)
                    .join(', ')}) cannot execute in live Playground mode without a member grant.
                </small>
              {/if}

              <div class="route-grid">
                <InputField
                  label="Max iterations"
                  type="number"
                  bind:value={playground.maxIterations}
                  min="1"
                  max="16"
                  step="1"
                  placeholder="5"
                  externalErrorId={errorIdFor('runLimits')}
                />
                <InputField
                  label="Max tool calls"
                  type="number"
                  bind:value={playground.maxToolCalls}
                  min="1"
                  max="32"
                  step="1"
                  placeholder="16"
                  externalErrorId={errorIdFor('runLimits')}
                />
              </div>
            </div>
          {/if}
        </div>
      {/if}
      {#if playground.mode === 'structured'}
        <div class="stack" data-testid="response-format-controls">
          <SelectField
            label="Response format"
            bind:value={
              () => effectiveStructuredFormat,
              (value: string) => {
                if (value === 'json_object' || value === 'json_schema') {
                  playground.responseFormat = value;
                }
              }
            }
            options={responseFormatOptions}
          />
          {#if effectiveStructuredFormat === 'json_schema'}
            <TextareaField
              label="JSON Schema"
              bind:value={playground.schemaJson}
              rows={12}
              class="mono"
              onkeydown={submitShortcut}
              spellcheck="false"
              externalErrorId={errorIdFor('schemaJson')}
            />
          {/if}
        </div>
      {/if}
    {:else}
      <TextareaField
        label="Request JSON"
        bind:value={playground.rawJson}
        rows={16}
        class="mono"
        onkeydown={submitShortcut}
        spellcheck="false"
        externalErrorId={errorIdFor('rawJson')}
        hint={playground.plan.kind === 'composer'
          ? 'Route slug overrides model on standard runs.'
          : 'Route slug binds the request target.'}
      />
    {/if}
    {#if playground.plan.kind === 'composer' && playground.activeOperation === 'generation'}
      <div class="form-field">
        <CheckField
          label="Stream the response"
          bind:checked={() => playground.streamEnabled, (checked) => playground.toggleStream(checked)}
          disabled={playground.streaming}
          aria-invalid={errorIdFor('stream') ? 'true' : undefined}
          aria-describedby={errorIdFor('stream')}
        />
        {#if playground.streamEnabled && playground.streamCheck === 'checking'}<small
            class="inline-status"
            role="status"
          >
            Checking streaming eligibility…
          </small>{:else if playground.streamEnabled && playground.streamCheckMessage}<small
            class="policy-note"
            role="status"
          >
            {playground.streamCheckMessage}
          </small>{/if}
      </div>
    {/if}
    {#if playground.validationField !== 'wildcardSuffix'}
      <FieldError id={validationErrorId} message={playground.validationError} />
    {/if}
    <RoutingPreferencesForm bind:value={playground.routing} id="playground-routing" disabled={running} />
    <PlaygroundDryRun {playground} />
  </div>

  <div class="composer-footer">
    <FormActions
      submit="Run test"
      busyLabel="Running…"
      busy={running}
      disabled={Boolean(playground.plan.submissionError)}
    >
      {#if playground.canCancel}<span
          use:handoffFocusOnUnmount={{
            container: () => composerEl,
            target: ['.composer-footer button[type="submit"]', promptTextarea]
          }}
        >
          <Button onclick={playground.cancel}>Cancel</Button>
        </span>{/if}
      {#if playground.hasOutput}
        <span
          use:handoffFocusOnUnmount={{
            container: () => composerEl,
            target: ['.composer-footer button[type="submit"]', promptTextarea]
          }}
        >
          <Button onclick={playground.clearResult}>Clear</Button>
        </span>
      {/if}
      <span class="shortcut-hint" aria-hidden="true">
        <kbd>{isMac ? '⌘' : 'Ctrl'}</kbd><kbd>↵</kbd>
      </span>
    </FormActions>
  </div>
</form>

<style>
  .composer {
    display: flex;
    flex-direction: column;
    min-width: 0;
    padding: 0;
    overflow: hidden;
  }
  .composer-body {
    flex: 1 1 auto;
    min-width: 0;
    min-height: 0;
    grid-template-columns: minmax(0, 1fr);
    align-content: start;
    padding: var(--pad-card);
    scroll-padding-block: var(--space);
  }
  .composer-footer {
    flex: none;
    padding: 0.75rem var(--pad-card);
    border-top: 1px solid var(--border-hairline);
    border-radius: 0 0 calc(var(--radius-card) - 1px) calc(var(--radius-card) - 1px);
    background: var(--surface);
  }
  @media (min-width: 64.001rem) {
    .composer {
      max-height: max(20rem, calc(100dvh - 10.5rem));
    }
    .composer-body {
      overflow-y: auto;
      overscroll-behavior-y: contain;
      scrollbar-width: thin;
    }
    .composer-footer {
      box-shadow: var(--shadow-sticky-bar);
    }
  }
  .route-grid {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: var(--space);
    align-items: start;
  }
  .wildcard-suffix-panel {
    display: grid;
    gap: 0.5rem;
    padding: 0.75rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface-subtle);
  }
  .wildcard-suffix-head {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.375rem;
  }
  .wildcard-suffix-head label {
    font-size: var(--text-control-sm);
    font-weight: 600;
  }
  .wildcard-matched-route {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .wildcard-matched-route code,
  .wildcard-hint code {
    color: var(--foreground);
    font-family: var(--font-mono);
  }
  .wildcard-suffix-input-row {
    display: flex;
    align-items: stretch;
    min-width: 0;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface);
    overflow: hidden;
  }
  .wildcard-suffix-input-row:focus-within {
    border-color: var(--focus);
    outline: 2px solid var(--focus);
    outline-offset: -1px;
  }
  .wildcard-prefix {
    display: inline-flex;
    align-items: center;
    padding: 0 0.625rem;
    border-right: 1px solid var(--border);
    background: var(--surface-subtle);
    color: var(--foreground-muted);
    font-family: var(--font-mono);
    font-size: var(--text-control-sm);
    white-space: nowrap;
    max-width: 55%;
    overflow: hidden;
    text-overflow: ellipsis;
  }
  .wildcard-suffix-input-row input {
    flex: 1 1 auto;
    min-width: 0;
    border: 0;
    border-radius: 0;
    background: transparent;
  }
  .wildcard-suffix-input-row input:focus {
    outline: none;
  }
  .wildcard-suggestions {
    display: flex;
    flex-wrap: wrap;
    gap: 0.375rem;
  }
  .wildcard-hint {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .tools-panel {
    min-width: 0;
    grid-template-columns: minmax(0, 1fr);
    padding: 0.75rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface-subtle);
  }
  .picker-label {
    font-size: var(--text-control-sm);
    font-weight: 600;
  }
  .mcp-checklist {
    display: grid;
    gap: 0.375rem;
    max-height: 12rem;
    overflow-y: auto;
    padding: 0.5rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface);
  }
  .mcp-option {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    font-size: var(--text-control-sm);
    cursor: pointer;
  }
  .mcp-option-name {
    flex: 1 1 auto;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .grant-warning {
    color: var(--warning);
  }
  .params-grid {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 0.375rem 0.75rem;
  }
  .params-grid > :global(.form-field) {
    display: grid;
    grid-template-rows: subgrid;
    grid-row: span 3;
    align-items: start;
    align-content: initial;
  }
  .thread-section {
    display: grid;
    gap: 0.5rem;
    padding: 0.75rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface-subtle);
  }
  .thread-head,
  .label-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
  }
  .thread-title {
    font-size: var(--text-control-sm);
    font-weight: 600;
  }
  .thread-actions {
    display: flex;
    align-items: center;
    gap: 0.375rem;
  }
  .thread-list {
    display: grid;
    gap: 0.5rem;
    max-height: 16rem;
    overflow-y: auto;
  }
  .thread-item {
    display: grid;
    gap: 0.375rem;
    padding: 0.5rem;
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-field);
    background: var(--surface);
  }
  .thread-item-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
  }
  .thread-item-actions {
    display: flex;
    align-items: center;
    gap: 0.25rem;
  }
  .turn-tool-calls {
    display: grid;
    gap: 0.25rem;
  }
  .turn-tool-call {
    display: flex;
    flex-wrap: wrap;
    align-items: baseline;
    gap: 0.375rem;
    padding: 0.375rem 0.5rem;
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-field);
    background: var(--surface-subtle);
    font-size: var(--text-caption);
  }
  .turn-tool-call-name {
    font-weight: 600;
  }
  .turn-tool-call-id {
    color: var(--foreground-muted);
  }
  .turn-tool-call-args {
    color: var(--foreground-muted);
    overflow-wrap: anywhere;
  }
  .tools-builder-panel {
    padding: 0.75rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface-subtle);
  }
  .tools-builder-head {
    display: flex;
    flex-wrap: wrap;
    align-items: end;
    gap: 0.75rem;
  }
  .tools-builder-head > :first-child {
    flex: 1 1 14rem;
    min-width: 0;
  }
  .tools-builder-head-action {
    flex-shrink: 0;
  }
  .tool-list {
    display: grid;
    gap: 0.375rem;
  }
  .tool-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    padding: 0.375rem 0.5rem;
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-field);
    background: var(--surface);
  }
  .tool-row-meta {
    display: grid;
    gap: 0.125rem;
    min-width: 0;
  }
  .tool-row-meta small {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .tool-builder-form {
    padding: 0.625rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface);
  }
  .prompt-dropzone {
    display: grid;
    gap: 0.5rem;
    border-radius: var(--radius-field);
    transition:
      background var(--duration-press) var(--ease-out),
      outline-color var(--duration-press) var(--ease-out);
  }
  .prompt-dropzone.dragging {
    background: var(--surface-subtle);
    outline: 2px dashed var(--border-selected);
    outline-offset: 4px;
  }
  .attachment-toolbar {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.375rem;
  }
  .attachment-hint {
    margin-left: auto;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .url-entry-row {
    display: flex;
    flex-wrap: wrap;
    align-items: end;
    gap: 0.5rem;
    padding: 0.625rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface-subtle);
  }
  .url-input-wrap {
    flex: 1 1 14rem;
    min-width: 0;
  }
  .url-entry-actions {
    display: flex;
    align-items: center;
    gap: 0.375rem;
  }
  .attachment-strip {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem;
  }
  .attachment-chip {
    display: inline-flex;
    align-items: center;
    gap: 0.5rem;
    max-width: 15rem;
    padding: 0.25rem 0.375rem 0.25rem 0.25rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface-subtle);
  }
  .attachment-thumb {
    width: 2.25rem;
    height: 2.25rem;
    object-fit: cover;
    border-radius: var(--radius-item);
    border: 1px solid var(--border-hairline);
    background: var(--surface);
    flex-shrink: 0;
  }
  .attachment-chip :global(.attachment-name) {
    font-size: var(--text-caption);
    color: var(--foreground);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .thread-item-head :global(select) {
    padding: 0.125rem 0.375rem;
    font-size: var(--text-caption);
  }
  .thread-item :global(textarea) {
    width: 100%;
    font-size: var(--text-body-sm);
    resize: vertical;
  }
  .label-row :global(.strict-badge) {
    font-family: var(--font-mono);
    font-size: var(--text-caption);
  }
  .public-gateway-panel {
    padding: 0.875rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
    background: var(--surface-subtle);
  }
  .gateway-warning {
    color: var(--warning);
  }
  .shortcut-hint {
    display: inline-flex;
    align-items: center;
    gap: 0.25rem;
    margin-left: auto;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .shortcut-hint kbd {
    padding: 0.05rem 0.4rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-item);
    font-family: var(--font-mono);
  }
  .helper-note {
    color: var(--foreground-muted);
  }
  .helper-note a {
    color: var(--foreground);
    text-decoration: underline;
    text-underline-offset: 2px;
  }
  .policy-note {
    color: var(--warning);
  }
  @media (max-width: 40rem) {
    .route-grid,
    .params-grid {
      grid-template-columns: minmax(0, 1fr);
    }
    .params-grid {
      gap: 0.75rem;
    }
    .params-grid > :global(.form-field) {
      grid-row: auto;
      grid-template-rows: none;
      align-content: start;
    }
  }
  @media (max-width: 40rem), (hover: none) {
    .shortcut-hint {
      display: none;
    }
  }
</style>
