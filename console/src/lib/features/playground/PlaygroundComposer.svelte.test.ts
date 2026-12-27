import { flushSync } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import type { PlaygroundImageAttachment, PlaygroundMessage } from './api';
import { MAX_IMAGE_ATTACHMENTS_PER_MESSAGE } from './imageAttachments';
import PlaygroundComposer from './PlaygroundComposer.svelte';
import type { PlaygroundState } from './playgroundState.svelte';
import { parseTools, type PlaygroundTool, type ResponseFormatMode, type ToolChoiceSelection } from './validation';

function makePlayground(messages: PlaygroundMessage[], options: { bedrockSelected?: boolean } = {}) {
  const state = $state({
    composer: 'basic' as const,
    mode: 'text' as const,
    operation: 'generation' as const,
    activeOperation: 'generation' as const,
    operationKnown: true,
    strictSelected: false,
    bedrockSelected: options.bedrockSelected ?? false,
    surface: 'openai' as const,
    model: 'support-chat',
    templateKey: '',
    systemPrompt: '',
    temperature: '',
    topP: '',
    maxOutputTokens: '',
    input: '',
    inputAttachments: [] as PlaygroundImageAttachment[],
    attachmentError: '',
    toolsJson: '',
    toolChoice: 'auto' as ToolChoiceSelection,
    responseFormat: 'json_schema' as ResponseFormatMode,
    toolSource: 'inline' as 'inline' | 'toolsets' | 'mcp_servers',
    selectedMcpServerIds: [] as string[],
    selectedToolsetIds: [] as string[],
    toolExecutionMode: 'validate' as 'validate' | 'live',
    maxIterations: '5',
    maxToolCalls: '16',
    mcpServers: {
      data: [] as Array<{
        id: string;
        name: string;
        enabled: boolean;
        transport: string;
        oauth?: unknown;
        delegation?: unknown;
      }>,
      isPending: false,
      isError: false,
      error: null,
      refetch: vi.fn()
    },
    toolsets: {
      data: [] as Array<{ id: string; name: string; retired: boolean; revision_id: string | null }>,
      isPending: false,
      isError: false,
      error: null,
      refetch: vi.fn()
    },
    toggleMcpServer(id: string) {
      state.selectedMcpServerIds = state.selectedMcpServerIds.includes(id)
        ? state.selectedMcpServerIds.filter((item) => item !== id)
        : [...state.selectedMcpServerIds, id];
    },
    toggleToolset(id: string) {
      state.selectedToolsetIds = state.selectedToolsetIds.includes(id)
        ? state.selectedToolsetIds.filter((item) => item !== id)
        : [...state.selectedToolsetIds, id];
    },
    schemaJson: '',
    get parsedTools(): PlaygroundTool[] {
      const parsed = parseTools(state.toolsJson);
      return parsed.ok && parsed.value ? parsed.value : [];
    },
    addTool(tool: PlaygroundTool) {
      const parsed = parseTools(state.toolsJson);
      if (!parsed.ok) return false;
      state.toolsJson = JSON.stringify([...(parsed.value ?? []), tool], null, 2);
      return true;
    },
    removeTool(index: number) {
      const parsed = parseTools(state.toolsJson);
      if (!parsed.ok || !parsed.value) return;
      const removed = parsed.value[index];
      const next = parsed.value.filter((_, i) => i !== index);
      state.toolsJson = next.length > 0 ? JSON.stringify(next, null, 2) : '';
      if (removed && state.toolChoice === `tool:${removed.name}`) {
        state.toolChoice = 'auto';
      }
    },
    rawJson: '',
    publicApiKey: '',
    nativeDialect: '',
    audioFiles: undefined,
    audioPrompt: '',
    audioTemperature: '',
    audioFormat: 'json',
    streamEnabled: false,
    streaming: false,
    streamCheck: 'idle' as const,
    streamCheckMessage: '',
    running: false,
    canCancel: false,
    hasOutput: false,
    validationError: '',
    validationField: null,
    routing: {
      strategy: 'balanced',
      prefer_providers: [],
      exclude_providers: [],
      max_latency_ms: '',
      max_cost_per_million: ''
    },
    messages,
    dryRunOpen: false,
    simulateKeyId: '',
    simulateSeed: '',
    simulationError: '',
    inspectDialect: '',
    apiKeys: { data: [] },
    simulation: { isPending: false },
    explain: vi.fn(),
    routes: { data: [], isPending: false, isError: false, error: null, refetch: vi.fn() },
    plan: {
      kind: 'composer' as const,
      inspection: { surface: 'openai' as const, registeredNative: false, dialect: '', dialects: [] },
      submissionError: null
    },
    get hasExternalImageAttachments() {
      return (
        state.inputAttachments.some((att) => !att.url.startsWith('data:')) ||
        state.messages.some((msg) => (msg.attachments ?? []).some((att) => !att.url.startsWith('data:')))
      );
    },
    submit: vi.fn(),
    cancel: vi.fn(),
    clearResult: vi.fn(),
    applyTemplate: vi.fn(),
    toggleStream: vi.fn(),
    appendMessage(role: 'user' | 'assistant', content: string) {
      state.messages = [...state.messages, { role, content }];
    },
    updateMessage(index: number, patch: Partial<PlaygroundMessage>) {
      state.messages = state.messages.map((msg, i) => (i === index ? { ...msg, ...patch } : msg));
    },
    addInputAttachments(attachments: readonly PlaygroundImageAttachment[]) {
      state.attachmentError = '';
      state.inputAttachments = [...state.inputAttachments, ...attachments];
      return true;
    },
    removeInputAttachment(index: number) {
      state.attachmentError = '';
      state.inputAttachments = state.inputAttachments.filter((_, i) => i !== index);
    },
    addMessageAttachments(messageIndex: number, attachments: readonly PlaygroundImageAttachment[]) {
      state.attachmentError = '';
      state.messages = state.messages.map((msg, i) =>
        i === messageIndex ? { ...msg, attachments: [...(msg.attachments ?? []), ...attachments] } : msg
      );
      return true;
    },
    removeMessageAttachment(messageIndex: number, attachmentIndex: number) {
      state.attachmentError = '';
      state.messages = state.messages.map((msg, i) =>
        i === messageIndex
          ? { ...msg, attachments: (msg.attachments ?? []).filter((_, idx) => idx !== attachmentIndex) }
          : msg
      );
    },
    removeMessage(index: number) {
      state.messages = state.messages.filter((_, i) => i !== index);
    },
    clearThread() {
      state.messages = [];
    }
  });
  return state;
}

describe('PlaygroundComposer focus handoff', () => {
  it('focuses the Prompt textarea when Clear thread unmounts the thread section', async () => {
    const playground = makePlayground([
      { role: 'user', content: 'Hello' },
      { role: 'assistant', content: 'Hi there' }
    ]);
    const { target } = mountWithState(
      PlaygroundComposer,
      { playground: playground as unknown as PlaygroundState },
      { attach: true }
    );

    const clearBtn = findButton(target, 'Clear thread')!;
    clearBtn.focus();
    clearBtn.click();
    flushSync();
    await Promise.resolve();

    const promptTextarea = target.querySelector<HTMLTextAreaElement>('textarea[data-prompt-input]')!;
    expect(target.querySelector('.thread-section')).toBeNull();
    expect(document.activeElement).toBe(promptTextarea);
  });

  it('focuses the next remaining Remove turn button and falls back to the Prompt textarea on last turn removal', async () => {
    const playground = makePlayground([
      { role: 'user', content: 'Turn 1' },
      { role: 'assistant', content: 'Turn 2' }
    ]);
    const { target } = mountWithState(
      PlaygroundComposer,
      { playground: playground as unknown as PlaygroundState },
      { attach: true }
    );

    const removeButtons = () => target.querySelectorAll<HTMLButtonElement>('[data-remove-turn]');
    expect(removeButtons()).toHaveLength(2);

    // Remove first turn -> focuses the remaining turn's remove button
    removeButtons()[0]!.focus();
    removeButtons()[0]!.click();
    flushSync();
    await Promise.resolve();

    expect(removeButtons()).toHaveLength(1);
    expect(document.activeElement).toBe(removeButtons()[0]);

    // Remove last turn -> focuses the Prompt textarea
    removeButtons()[0]!.focus();
    removeButtons()[0]!.click();
    flushSync();
    await Promise.resolve();

    const promptTextarea = target.querySelector<HTMLTextAreaElement>('textarea[data-prompt-input]')!;
    expect(document.activeElement).toBe(promptTextarea);
  });

  it('moves focus to the next remaining turn image remove button and falls back to the turn attach button or prompt textarea', async () => {
    const playground = makePlayground([
      {
        role: 'user',
        content: 'Describe these',
        attachments: [
          { url: 'https://example.com/a.png', detail: 'auto' },
          { url: 'https://example.com/b.png', detail: 'auto' }
        ]
      }
    ]);
    const { target } = mountWithState(
      PlaygroundComposer,
      { playground: playground as unknown as PlaygroundState },
      { attach: true }
    );

    const turnRemoveButtons = () => target.querySelectorAll<HTMLButtonElement>('[data-remove-turn-image="0"]');
    expect(turnRemoveButtons()).toHaveLength(2);

    turnRemoveButtons()[0]!.focus();
    turnRemoveButtons()[0]!.click();
    flushSync();
    await Promise.resolve();

    expect(turnRemoveButtons()).toHaveLength(1);
    expect(document.activeElement).toBe(turnRemoveButtons()[0]);

    turnRemoveButtons()[0]!.focus();
    turnRemoveButtons()[0]!.click();
    flushSync();
    await Promise.resolve();

    const turnAttachBtn = target.querySelector<HTMLButtonElement>('[data-attach-turn-image="0"]')!;
    expect(turnRemoveButtons()).toHaveLength(0);
    expect(document.activeElement).toBe(turnAttachBtn);
  });

  it('moves focus to the next remaining prompt image remove button and falls back to Attach images', async () => {
    const playground = makePlayground([]);
    playground.inputAttachments = [
      { url: 'https://example.com/1.png', detail: 'auto' },
      { url: 'https://example.com/2.png', detail: 'auto' }
    ];
    const { target } = mountWithState(
      PlaygroundComposer,
      { playground: playground as unknown as PlaygroundState },
      { attach: true }
    );

    const promptRemoveButtons = () => target.querySelectorAll<HTMLButtonElement>('[data-remove-prompt-image]');
    expect(promptRemoveButtons()).toHaveLength(2);

    promptRemoveButtons()[0]!.focus();
    promptRemoveButtons()[0]!.click();
    flushSync();
    await Promise.resolve();

    expect(promptRemoveButtons()).toHaveLength(1);
    expect(document.activeElement).toBe(promptRemoveButtons()[0]);

    promptRemoveButtons()[0]!.focus();
    promptRemoveButtons()[0]!.click();
    flushSync();
    await Promise.resolve();

    const attachBtn = target.querySelector<HTMLButtonElement>('[data-attach-prompt-image]')!;
    expect(promptRemoveButtons()).toHaveLength(0);
    expect(document.activeElement).toBe(attachBtn);
  });

  it('exposes disclosure ARIA on Add image URL and restores focus on Cancel, Escape, Add, and attachment limit', async () => {
    const playground = makePlayground([]);
    const { target } = mountWithState(
      PlaygroundComposer,
      { playground: playground as unknown as PlaygroundState },
      { attach: true }
    );

    const addUrlToggle = findButton(target, 'Add image URL')!;
    const promptTextarea = target.querySelector<HTMLTextAreaElement>('textarea[data-prompt-input]')!;

    // Closed state: aria-expanded="false", no dangling aria-controls
    expect(addUrlToggle.getAttribute('aria-expanded')).toBe('false');
    expect(addUrlToggle.getAttribute('aria-controls')).toBeNull();

    // Open state: aria-expanded="true" and aria-controls matches .url-entry-row id
    addUrlToggle.click();
    flushSync();
    const entryRow = target.querySelector<HTMLElement>('[data-testid="image-url-entry"]')!;
    expect(entryRow.id).toBeTruthy();
    expect(addUrlToggle.getAttribute('aria-expanded')).toBe('true');
    expect(addUrlToggle.getAttribute('aria-controls')).toBe(entryRow.id);

    // Close via Cancel -> focus returns to Add image URL
    const cancelBtn = findButton(entryRow, 'Cancel')!;
    cancelBtn.focus();
    cancelBtn.click();
    flushSync();
    await Promise.resolve();
    expect(target.querySelector('[data-testid="image-url-entry"]')).toBeNull();
    expect(addUrlToggle.getAttribute('aria-expanded')).toBe('false');
    expect(addUrlToggle.getAttribute('aria-controls')).toBeNull();
    expect(document.activeElement).toBe(addUrlToggle);

    // Close via Escape -> focus returns to Add image URL
    addUrlToggle.click();
    flushSync();
    const urlInputEsc = target.querySelector<HTMLInputElement>('[data-testid="image-url-entry"] input[type="url"]')!;
    urlInputEsc.focus();
    urlInputEsc.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
    flushSync();
    await Promise.resolve();
    expect(target.querySelector('[data-testid="image-url-entry"]')).toBeNull();
    expect(document.activeElement).toBe(addUrlToggle);

    // Close via Add (below limit) -> focus returns to Add image URL
    addUrlToggle.click();
    flushSync();
    const urlInputAdd = target.querySelector<HTMLInputElement>('[data-testid="image-url-entry"] input[type="url"]')!;
    urlInputAdd.value = 'https://example.com/one.png';
    urlInputAdd.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();
    const addBtn = findButton(target.querySelector('[data-testid="image-url-entry"]')!, 'Add')!;
    addBtn.focus();
    addBtn.click();
    flushSync();
    await Promise.resolve();
    expect(target.querySelector('[data-testid="image-url-entry"]')).toBeNull();
    expect(document.activeElement).toBe(addUrlToggle);

    // Close via Add reaching MAX_IMAGE_ATTACHMENTS_PER_MESSAGE -> Add image URL disables, falls back to Prompt textarea
    playground.inputAttachments = Array.from({ length: MAX_IMAGE_ATTACHMENTS_PER_MESSAGE - 1 }, (_, i) => ({
      url: `https://example.com/${i + 1}.png`,
      detail: 'auto' as const
    }));
    flushSync();
    addUrlToggle.click();
    flushSync();
    const urlInputMax = target.querySelector<HTMLInputElement>('[data-testid="image-url-entry"] input[type="url"]')!;
    urlInputMax.value = 'https://example.com/final.png';
    urlInputMax.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();
    const addMaxBtn = findButton(target.querySelector('[data-testid="image-url-entry"]')!, 'Add')!;
    addMaxBtn.focus();
    addMaxBtn.click();
    flushSync();
    await Promise.resolve();
    expect(target.querySelector('[data-testid="image-url-entry"]')).toBeNull();
    expect(addUrlToggle.disabled).toBe(true);
    expect(document.activeElement).toBe(promptTextarea);
  });
});

describe('PlaygroundComposer image attachments', () => {
  it('attaches an https:// image URL, renders a removable thumbnail, and shows Bedrock guidance', () => {
    const playground = makePlayground([], { bedrockSelected: true });
    const { target } = mountWithState(
      PlaygroundComposer,
      { playground: playground as unknown as PlaygroundState },
      { attach: true }
    );

    findButton(target, 'Add image URL')!.click();
    flushSync();

    const urlInput = target.querySelector<HTMLInputElement>('[data-testid="image-url-entry"] input[type="url"]')!;
    urlInput.value = 'https://example.com/chart.png';
    urlInput.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();

    findButton(target, 'Add')!.click();
    flushSync();

    expect(playground.inputAttachments).toHaveLength(1);
    const thumb = target.querySelector<HTMLImageElement>('[data-testid="prompt-attachment-0"] img')!;
    expect(thumb.src).toBe('https://example.com/chart.png');
    expect(target.querySelector('[data-testid="bedrock-url-guidance"]')?.textContent).toContain('Bedrock');

    const removeBtn = target.querySelector<HTMLButtonElement>('button[aria-label="Remove image 1"]')!;
    removeBtn.click();
    flushSync();

    expect(playground.inputAttachments).toHaveLength(0);
    expect(target.querySelector('[data-testid="prompt-attachments"]')).toBeNull();
  });

  it('validates uploaded file MIME types inline and attaches supported PNG files', async () => {
    const playground = makePlayground([]);
    const { target } = mountWithState(
      PlaygroundComposer,
      { playground: playground as unknown as PlaygroundState },
      { attach: true }
    );

    const fileInput = target.querySelector<HTMLInputElement>('[data-testid="prompt-image-file-input"]')!;
    const badFile = new File(['<svg/>'], 'bad.svg', { type: 'image/svg+xml' });
    Object.defineProperty(fileInput, 'files', { value: [badFile], configurable: true });
    fileInput.dispatchEvent(new Event('change', { bubbles: true }));
    await eventually(() => {
      flushSync();
      expect(playground.attachmentError).toContain('Unsupported image type');
    });

    const goodFile = new File([new Uint8Array([137, 80, 78, 71])], 'ok.png', { type: 'image/png' });
    Object.defineProperty(fileInput, 'files', { value: [goodFile], configurable: true });
    fileInput.dispatchEvent(new Event('change', { bubbles: true }));
    await eventually(() => {
      flushSync();
      expect(playground.inputAttachments).toHaveLength(1);
    });
    expect(playground.attachmentError).toBe('');
    expect(target.querySelector('[data-testid="prompt-attachment-0"]')).not.toBeNull();
  });
});

describe('PlaygroundComposer wildcard suffix picker', () => {
  it('renders inline suffix picker, applies target suggestions, and focuses suffix input with accessible error on empty submit', async () => {
    const base = makePlayground([]);
    const state = $state({
      ...base,
      model: 'team/chat/*',
      validationField: null as 'wildcardSuffix' | null,
      selectedRoute: undefined as { slug: string } | undefined,
      wildcardRoute: { slug: 'team/chat/*' },
      wildcardPrefix: 'team/chat/',
      wildcardSuffix: '',
      wildcardSuffixSuggestions: ['gpt-4o', 'gpt-4o-mini'],
      clearBoundWildcard: vi.fn(),
      setWildcardSuffix(suffix: string) {
        state.wildcardSuffix = suffix;
        state.model = suffix ? `team/chat/${suffix}` : 'team/chat/*';
        state.selectedRoute = suffix ? { slug: 'team/chat/*' } : undefined;
        state.validationError = '';
        state.validationField = null;
      },
      submit: vi.fn(async (event: SubmitEvent) => {
        event.preventDefault();
        if (!state.wildcardSuffix.trim()) {
          state.validationError = 'Enter or choose a model suffix for team/chat/*.';
          state.validationField = 'wildcardSuffix';
        }
      })
    });

    const { target } = mountWithState(
      PlaygroundComposer,
      { playground: state as unknown as PlaygroundState },
      { attach: true }
    );

    const picker = target.querySelector('[data-testid="wildcard-suffix-picker"]');
    expect(picker).not.toBeNull();
    expect(picker?.textContent).toContain('team/chat/*');

    const suffixInput = target.querySelector<HTMLInputElement>('#playground-wildcard-suffix')!;
    expect(suffixInput).not.toBeNull();

    // Submit with empty suffix -> blocks, sets aria-invalid + aria-describedby error, and focuses suffix input
    const form = target.querySelector<HTMLFormElement>('form')!;
    form.dispatchEvent(new SubmitEvent('submit', { bubbles: true, cancelable: true }));
    await Promise.resolve();
    flushSync();

    expect(state.validationField).toBe('wildcardSuffix');
    expect(suffixInput.getAttribute('aria-invalid')).toBe('true');
    const describedBy = suffixInput.getAttribute('aria-describedby') ?? '';
    const errorEl = target.querySelector('[role="alert"]');
    expect(errorEl?.textContent).toContain('team/chat/*');
    expect(describedBy).toContain(errorEl?.id ?? '');
    expect(document.activeElement).toBe(suffixInput);

    // Click suggestion pill -> expands concrete model slug and clears error
    findButton(target, 'gpt-4o')!.click();
    flushSync();

    expect(state.model).toBe('team/chat/gpt-4o');
    expect(suffixInput.value).toBe('gpt-4o');
    expect(picker?.textContent).toContain('Sending team/chat/gpt-4o');
    expect(suffixInput.getAttribute('aria-invalid')).toBeNull();
  });
});

describe('PlaygroundComposer tool builder, response format, and tool thread', () => {
  it('adds and removes tools synchronized with toolsJson and resets tool_choice when a selected tool is removed', () => {
    const playground = makePlayground([]);
    (playground as unknown as { mode: string }).mode = 'tools';
    const { target } = mountWithState(
      PlaygroundComposer,
      { playground: playground as unknown as PlaygroundState },
      { attach: true }
    );

    findButton(target, 'Add tool')!.click();
    flushSync();

    setFieldValue(findControl(target, 'Tool name', HTMLInputElement), 'lookup_order');
    setFieldValue(findControl(target, 'Description (optional)', HTMLInputElement), 'Look up an order');
    setFieldValue(
      findControl(target, 'Parameters JSON schema', HTMLTextAreaElement),
      '{"type":"object","properties":{"order_id":{"type":"string"}},"required":["order_id"]}'
    );

    findButton(target, 'Save tool')!.click();
    flushSync();

    expect(playground.toolsJson).toContain('"lookup_order"');
    expect(target.querySelector('[data-testid="configured-tool-0"]')?.textContent).toContain('lookup_order');

    const toolChoiceSelect = findControl(target, 'Tool choice', HTMLSelectElement);
    setFieldValue(toolChoiceSelect, 'tool:lookup_order');
    expect(playground.toolChoice).toBe('tool:lookup_order');

    const removeBtn = target.querySelector<HTMLButtonElement>('button[aria-label="Remove tool lookup_order"]')!;
    removeBtn.click();
    flushSync();

    expect(playground.toolsJson).toBe('');
    expect(playground.toolChoice).toBe('auto');
  });

  it('toggles JSON Schema visibility across text, json_object, and json_schema response formats', () => {
    const playground = makePlayground([]);
    (playground as unknown as { mode: string }).mode = 'structured';
    const { target } = mountWithState(
      PlaygroundComposer,
      { playground: playground as unknown as PlaygroundState },
      { attach: true }
    );

    const formatSelect = findControl(target, 'Response format', HTMLSelectElement);
    expect(formatSelect.value).toBe('json_schema');
    expect(target.textContent).toContain('JSON Schema');

    setFieldValue(formatSelect, 'json_object');
    expect(playground.responseFormat).toBe('json_object');
    expect(target.querySelector('textarea[spellcheck="false"]')).toBeNull();

    setFieldValue(formatSelect, 'text');
    expect(playground.responseFormat).toBe('text');
    expect(target.querySelector('textarea[spellcheck="false"]')).toBeNull();

    setFieldValue(formatSelect, 'json_schema');
    expect(target.querySelector('textarea[spellcheck="false"]')).not.toBeNull();
  });

  it('renders assistant tool_calls and tool turns with tool_call_id in the conversation thread', () => {
    const playground = makePlayground([
      { role: 'user', content: 'Weather in Paris?' },
      {
        role: 'assistant',
        content: '',
        tool_calls: [{ id: 'call_1', name: 'get_weather', arguments: '{"city":"Paris"}' }]
      },
      { role: 'tool', tool_call_id: 'call_1', content: '{"temp_c":22}' }
    ]);
    const { target } = mountWithState(
      PlaygroundComposer,
      { playground: playground as unknown as PlaygroundState },
      { attach: true }
    );

    const callsEl = target.querySelector('[data-testid="turn-1-tool-calls"]');
    expect(callsEl?.textContent).toContain('get_weather');
    expect(callsEl?.textContent).toContain('call_1');
    expect(callsEl?.textContent).toContain('{"city":"Paris"}');

    const toolIdInput = findControl(target, 'Turn 3 tool call ID', HTMLInputElement);
    expect(toolIdInput.value).toBe('call_1');
  });
});

describe('PlaygroundComposer MCP tools controls', () => {
  it('switches between inline JSON, published toolsets, and MCP servers with validate/live mode and grant warning', () => {
    const base = makePlayground([]);
    const state = $state({
      ...base,
      mode: 'tools' as const,
      toolsets: {
        data: [
          { id: 'ts-1', name: 'Support tools', retired: false, revision_id: 'rev-1' },
          { id: 'ts-draft', name: 'Draft tools', retired: false, revision_id: null },
          { id: 'ts-retired', name: 'Retired tools', retired: true, revision_id: 'rev-2' }
        ],
        isPending: false,
        isError: false,
        error: null,
        refetch: vi.fn()
      },
      mcpServers: {
        data: [
          { id: 'srv-1', name: 'GitHub MCP', enabled: true, transport: 'streamable_http', oauth: { enabled: true } },
          { id: 'srv-2', name: 'Docs MCP', enabled: true, transport: 'stdio' }
        ],
        isPending: false,
        isError: false,
        error: null,
        refetch: vi.fn()
      },
      toggleMcpServer(id: string) {
        state.selectedMcpServerIds = state.selectedMcpServerIds.includes(id)
          ? state.selectedMcpServerIds.filter((item) => item !== id)
          : [...state.selectedMcpServerIds, id];
      },
      toggleToolset(id: string) {
        state.selectedToolsetIds = state.selectedToolsetIds.includes(id)
          ? state.selectedToolsetIds.filter((item) => item !== id)
          : [...state.selectedToolsetIds, id];
      }
    });

    const { target } = mountWithState(
      PlaygroundComposer,
      { playground: state as unknown as PlaygroundState },
      { attach: true }
    );

    expect(target.querySelector('[data-testid="playground-tools-panel"]')?.textContent).toContain(
      'Static inline tool schemas are sent to the model without server-side execution.'
    );

    // Switch to Published toolsets -> only published toolsets appear
    const toolsetsRadio = target.querySelector<HTMLInputElement>(
      'input[name="playground-tool-source"][value="toolsets"]'
    )!;
    toolsetsRadio.click();
    flushSync();
    const toolsetPicker = target.querySelector('[data-testid="playground-toolset-picker"]')!;
    expect(toolsetPicker.textContent).toContain('Support tools');
    expect(toolsetPicker.textContent).not.toContain('Draft tools');

    // Switch to MCP servers, select OAuth server, switch to Live mode -> grant warning renders
    const mcpRadio = target.querySelector<HTMLInputElement>(
      'input[name="playground-tool-source"][value="mcp_servers"]'
    )!;
    mcpRadio.click();
    flushSync();
    const serverCheckboxes = target.querySelectorAll<HTMLInputElement>(
      '[data-testid="playground-mcp-server-picker"] input[type="checkbox"]'
    );
    expect(serverCheckboxes).toHaveLength(2);
    serverCheckboxes[0]!.click();
    flushSync();
    expect(state.selectedMcpServerIds).toEqual(['srv-1']);
    expect(target.querySelector('[data-testid="mcp-grant-warning"]')).toBeNull();

    const liveRadio = target.querySelector<HTMLInputElement>(
      'input[name="playground-tool-execution-mode"][value="live"]'
    )!;
    liveRadio.click();
    flushSync();
    expect(target.querySelector('[data-testid="mcp-grant-warning"]')?.textContent).toContain('GitHub MCP');
  });
});
