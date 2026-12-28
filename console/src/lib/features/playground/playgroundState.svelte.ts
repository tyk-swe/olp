import { page } from '$app/state';
import { createQuery } from '@tanstack/svelte-query';
import { onDestroy, untrack } from 'svelte';
import { selectActiveRoutes, routeQueries } from '#lib/domain/routes/api.js';
import { getRequestPayload } from '#lib/features/usage/history/api.js';
import { errorMessage } from '#lib/management/http.js';
import { publicationQueries } from '#lib/domain/publications/api.js';
import { listServers } from '#lib/features/agents/servers/serverApi.js';
import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
import { playgroundTemplates, templateFor, type PlaygroundOperation } from '#lib/requestTemplates.js';
import {
  isWildcardRouteSlug,
  resolveRequestRoute,
  resolveWildcardRoute,
  validateWildcardSuffix,
  wildcardRoutePrefix,
  wildcardTargetSuffixSuggestions
} from '#lib/routeIdentity.js';
import type { PlaygroundImageAttachment, PlaygroundMessage, PlaygroundToolExecutionMode } from './api';
import type { TranslationFormat } from './audioTranslation';
import { nativeChatRequest } from './browserContinuation';
import { CompareState } from './compareState.svelte';
import { hasExternalImageUrls, routeHasBedrockTarget, validateMultimodalPayloadBudget } from './imageAttachments';
import { PlaygroundExecution } from './playgroundExecution.svelte';
import { PlaygroundHistoryState } from './playgroundHistory.svelte';
import { PlaygroundInspection } from './playgroundInspection.svelte';
import { PromptLibraryState } from './promptLibraryState.svelte';
import { resolvePlaygroundPlan, type Composer, type Mode, type PlaygroundSurface } from './playgroundPlan';
import {
  hasExplicitPlaygroundParams,
  resolvePlaygroundInitialParams,
  type PlaygroundInitialParams
} from './playgroundParams';
import { cloneMessage, type PlaygroundPresetParams, type PlaygroundSessionSnapshot } from './playgroundStorage';
import { extractReplayFields } from './replayPayload';
import { StreamCapabilityCheck } from './streamCapability.svelte';
import {
  buildPlaygroundRequest,
  buildStrictBasicRequest,
  composeMessages,
  parseMaxIterations,
  parseMaxOutputTokens,
  parseMaxToolCalls,
  parseResponseSchema,
  parseRoutingPreferences,
  parseTemperature,
  parseToolChoice,
  parseTools,
  parseTopP,
  type PlaygroundTool,
  type PlaygroundToolSource,
  type ResponseFormatMode,
  type ToolChoiceSelection
} from './validation';

export type PlaygroundValidationField =
  | 'model'
  | 'wildcardSuffix'
  | 'operation'
  | 'nativeDialect'
  | 'publicApiKey'
  | 'audioFile'
  | 'temperature'
  | 'topP'
  | 'maxOutputTokens'
  | 'input'
  | 'toolsJson'
  | 'toolChoice'
  | 'mcpTools'
  | 'runLimits'
  | 'schemaJson'
  | 'rawJson'
  | 'stream'
  | 'variables';

export type PlaygroundViewMode = 'single' | 'compare';

export function orderCompareRouteSlugs(routes: readonly string[], activeModel: string): string[] {
  const ordered: string[] = [];
  const active = activeModel.trim();
  if (active && !isWildcardRouteSlug(active)) {
    ordered.push(active);
  }
  for (const slug of routes) {
    const trimmed = slug.trim();
    if (!trimmed || isWildcardRouteSlug(trimmed) || ordered.includes(trimmed)) continue;
    ordered.push(trimmed);
  }
  return ordered;
}

const defaultToolsJson =
  '[\n  {\n    "name": "get_weather",\n    "description": "Get weather for a city",\n    "input_schema": {\n      "type": "object",\n      "properties": { "city": { "type": "string" } },\n      "required": ["city"]\n    }\n  }\n]';

const defaultSchemaJson =
  '{\n  "type": "object",\n  "properties": {\n    "answer": { "type": "string" }\n  },\n  "required": ["answer"],\n  "additionalProperties": false\n}';

export class PlaygroundState {
  private routingPreferences = $state('{}');
  get routing() {
    return this.routingPreferences;
  }
  set routing(value: string) {
    if (value === this.routingPreferences) return;
    this.routingPreferences = value;
    this.streamCapability.schedule();
  }

  viewMode = $state<PlaygroundViewMode>('single');
  exportOpen = $state(false);
  mode = $state<Mode>('text');
  composer = $state<Composer>('basic');
  operation = $state<PlaygroundOperation>('generation');
  surface = $state<PlaygroundSurface>('openai');
  model = $state('');
  input = $state('');
  inputAttachments = $state<PlaygroundImageAttachment[]>([]);
  attachmentError = $state('');
  systemPrompt = $state('');
  messages = $state<PlaygroundMessage[]>([]);
  rawJson = $state(JSON.stringify(playgroundTemplates[0].request, null, 2));
  templateKey = $state(playgroundTemplates[0].key);
  nativeDialect = $state('');
  inspectDialect = $state('');
  temperature = $state('');
  topP = $state('');
  maxOutputTokens = $state('');
  toolsJson = $state(defaultToolsJson);
  toolChoice = $state<ToolChoiceSelection>('auto');
  responseFormat = $state<ResponseFormatMode>('json_schema');
  toolSource = $state<PlaygroundToolSource>('inline');
  selectedMcpServerIds = $state<string[]>([]);
  selectedToolsetIds = $state<string[]>([]);
  toolExecutionMode = $state<PlaygroundToolExecutionMode>('validate');
  maxIterations = $state('5');
  maxToolCalls = $state('16');
  schemaJson = $state(defaultSchemaJson);
  standardToolResults = $state<string[]>([]);
  publicApiKey = $state('');
  audioFiles = $state.raw<FileList | undefined>(undefined);
  audioPrompt = $state('');
  audioTemperature = $state('');
  audioFormat = $state<TranslationFormat>('json');
  validationError = $state('');
  validationField = $state<PlaygroundValidationField | null>(null);
  replayRequestId = $state<string | null>(null);
  replayLoading = $state(false);
  replayLoaded = $state(false);
  replayError = $state('');
  private boundWildcardSlug = $state<string | null>(null);
  private replayController: AbortController | null = null;

  routes = createQuery(() => ({ ...routeQueries.all(), select: selectActiveRoutes }));
  selectedRoute = $derived(resolveRequestRoute(this.routes.data ?? [], this.model));
  wildcardRoute = $derived.by(() => {
    const routes = this.routes.data ?? [];
    const literal = resolveWildcardRoute(routes, this.model);
    if (literal) return literal;
    if (this.selectedRoute) {
      return isWildcardRouteSlug(this.selectedRoute.slug) ? this.selectedRoute : undefined;
    }
    if (this.boundWildcardSlug) {
      const bound = routes.find((route) => route.slug === this.boundWildcardSlug && isWildcardRouteSlug(route.slug));
      if (bound && this.model.trimStart().startsWith(wildcardRoutePrefix(bound.slug))) {
        return bound;
      }
    }
    return undefined;
  });
  wildcardPrefix = $derived(this.wildcardRoute ? wildcardRoutePrefix(this.wildcardRoute.slug) : '');
  wildcardSuffix = $derived.by(() => {
    if (!this.wildcardRoute) return '';
    const trimmed = this.model.trim();
    if (trimmed === this.wildcardRoute.slug) return '';
    const leadingTrimmed = this.model.trimStart();
    return leadingTrimmed.startsWith(this.wildcardPrefix) ? leadingTrimmed.slice(this.wildcardPrefix.length) : '';
  });
  wildcardSuffixSuggestions = $derived(this.wildcardRoute ? wildcardTargetSuffixSuggestions(this.wildcardRoute) : []);
  strictSelected = $derived(this.selectedRoute?.latest_revision?.fidelity?.mode === 'strict');
  mcpServers = createQuery(() => ({
    queryKey: ['mcp-servers'] as const,
    queryFn: ({ signal }) => listServers(signal),
    enabled:
      this.composer === 'basic' && !this.strictSelected && this.mode === 'tools' && this.toolSource === 'mcp_servers'
  }));
  toolsets = createQuery(() => ({
    ...publicationQueries.list('toolsets'),
    enabled:
      this.composer === 'basic' && !this.strictSelected && this.mode === 'tools' && this.toolSource === 'toolsets'
  }));
  bedrockSelected = $derived(routeHasBedrockTarget(this.selectedRoute));
  hasExternalImageAttachments = $derived(hasExternalImageUrls(this.messages, this.inputAttachments));
  parsedTools = $derived.by<PlaygroundTool[]>(() => {
    const parsed = parseTools(this.toolsJson);
    return parsed.ok && parsed.value ? parsed.value : [];
  });
  routeOperations = $derived(this.selectedRoute?.latest_revision?.operations ?? null);
  activeOperation = $derived<PlaygroundOperation>(this.composer === 'advanced' ? this.operation : 'generation');
  operationKnown = $derived(this.routeOperations == null || this.routeOperations.includes(this.activeOperation));

  evaluationContext = $state.raw<{ projectId?: string; variables: Record<string, string> } | null>(null);
  private submitEpoch = 0;

  private readonly capturePrincipal = usePrincipalLifetime(() => {
    this.submitEpoch += 1;
    this.publicApiKey = '';
    this.audioFiles = undefined;
    this.streamCapability.reset();
    this.execution.resetForPrincipalChange();
    this.evaluationContext = null;
    this.compare.resetForPrincipalChange();
    this.promptLibrary.resetForPrincipalChange();
    this.messages = [];
    this.inputAttachments = [];
    this.attachmentError = '';
    this.standardToolResults = [];
    this.toolChoice = 'auto';
    this.selectedMcpServerIds = [];
    this.selectedToolsetIds = [];
    this.validationError = '';
    this.validationField = null;
    this.replayController?.abort();
    this.replayController = null;
    this.replayLoading = false;
    this.replayLoaded = false;
    this.replayError = '';
    this.boundWildcardSlug = null;
    this.inspection.reset();
    this.history?.resetForPrincipalChange();
  });

  readonly history!: PlaygroundHistoryState;

  private readonly streamCapability = new StreamCapabilityCheck(
    () => ({
      route: this.model.trim(),
      hasActiveRoute: Boolean(this.selectedRoute),
      surface: this.surface,
      routing: this.routingPreferences
    }),
    this.capturePrincipal
  );

  private readonly execution = new PlaygroundExecution(this.capturePrincipal);

  readonly compare: CompareState = new CompareState(
    () => ({
      surface: this.surface,
      systemPrompt: this.systemPrompt,
      temperature: this.temperature,
      topP: this.topP,
      maxOutputTokens: this.maxOutputTokens,
      stream: this.compare.streamEnabled,
      validateVariables: this.promptLibrary.validateVariables,
      renderText: this.promptLibrary.renderText,
      renderMessages: this.promptLibrary.renderMessages
    }),
    this.capturePrincipal
  );

  readonly promptLibrary: PromptLibraryState = new PromptLibraryState(
    {
      readTexts: () => [
        this.systemPrompt,
        this.input,
        ...this.messages.map((message) => message.content),
        this.compare.followUpInput
      ],
      applyLoadedFields: (fields) => {
        this.systemPrompt = fields.systemPrompt;
        this.messages = fields.messages;
        this.input = fields.input;
        this.inputAttachments = [];
        this.attachmentError = '';
        this.temperature = fields.temperature;
        this.topP = fields.topP;
        this.maxOutputTokens = fields.maxOutputTokens;
        if (this.viewMode === 'compare') {
          if (fields.input) {
            this.compare.followUpInput = fields.input;
          } else {
            const lastUser = [...fields.messages].reverse().find((message) => message.role === 'user');
            if (lastUser) this.compare.followUpInput = lastUser.content;
          }
        }
      }
    },
    this.capturePrincipal
  );

  plan = $derived(
    resolvePlaygroundPlan({
      composer: this.composer,
      operation: this.operation,
      surface: this.surface,
      strict: this.strictSelected,
      template: this.templateKey,
      nativeDialect: this.nativeDialect,
      inspectDialect: this.inspectDialect,
      stream: this.streamCapability.enabled,
      operationKnown: this.operationKnown,
      route: this.model,
      apiKey: this.publicApiKey,
      hasAudioFile: Boolean(this.audioFiles?.[0])
    })
  );

  private readonly inspection = new PlaygroundInspection(
    () => ({
      composer: this.composer,
      model: this.model,
      surface: this.surface,
      operation: this.operation,
      activeOperation: this.activeOperation,
      rawJson: this.rawJson,
      routing: this.routingPreferences,
      stream: this.streamCapability.enabled,
      inspectDialect: this.inspectDialect,
      nativeDialect: this.nativeDialect,
      plan: this.plan
    }),
    this.capturePrincipal
  );

  explanation = $derived(
    this.inspection.explanationFor(this.execution.streamDone?.routing, this.execution.mutation.data?.routing)
  );

  get streamEnabled() {
    return this.streamCapability.enabled;
  }
  get streamCheck() {
    return this.streamCapability.status;
  }
  get streamCheckMessage() {
    return this.streamCapability.message;
  }

  get mutation() {
    return this.execution.mutation;
  }
  get streaming() {
    return this.execution.streaming;
  }
  get streamText() {
    return this.execution.streamText;
  }
  get streamAssistantText() {
    return this.execution.streamAssistantText;
  }
  get streamToolExecutions() {
    return this.execution.streamToolExecutions;
  }
  get streamDone() {
    return this.execution.streamDone;
  }
  get streamProblem() {
    return this.execution.streamProblem;
  }
  get completedRequest() {
    return this.execution.completedRequest;
  }
  get hasStream() {
    return this.execution.hasStream;
  }
  get running() {
    return this.execution.running;
  }
  get canCancel() {
    return this.execution.canCancel;
  }
  get hasOutput() {
    return this.execution.hasOutput || this.messages.length > 0;
  }
  get publicMode() {
    return this.execution.publicMode;
  }
  get publicBusy() {
    return this.execution.publicBusy;
  }
  get publicError() {
    return this.execution.publicError;
  }
  get publicLatencyMs() {
    return this.execution.publicLatencyMs;
  }
  get nativeResult() {
    return this.execution.nativeResult;
  }
  get audioResult() {
    return this.execution.audioResult;
  }
  get strictTurns() {
    return this.execution.strictTurns;
  }
  get strictActiveIndex() {
    return this.execution.strictActiveIndex;
  }
  get strictActiveTurn() {
    return this.execution.strictActiveTurn;
  }
  get strictToolCalls() {
    return this.execution.strictToolCalls;
  }
  get strictToolResults() {
    return this.execution.strictToolResults;
  }
  set strictToolResults(value: string[]) {
    this.execution.strictToolResults = value;
  }
  get strictPending() {
    return this.execution.strictPending;
  }
  get strictRoute() {
    return this.execution.strictRoute;
  }

  get dryRunOpen() {
    return this.inspection.open;
  }
  set dryRunOpen(value: boolean) {
    this.inspection.open = value;
  }
  get apiKeys() {
    return this.inspection.apiKeys;
  }
  get simulation() {
    return this.inspection.simulation;
  }
  get simulateKeyId() {
    return this.inspection.keyId;
  }
  set simulateKeyId(value: string) {
    this.inspection.keyId = value;
  }
  get simulateSeed() {
    return this.inspection.seed;
  }
  set simulateSeed(value: string) {
    this.inspection.seed = value;
  }
  get simulationError() {
    return this.inspection.error;
  }

  setViewMode = (mode: PlaygroundViewMode) => {
    this.viewMode = mode;
    if (mode === 'compare') this.seedCompareRoutes();
  };

  clearBoundWildcard = () => {
    this.boundWildcardSlug = null;
  };

  setWildcardSuffix = (suffix: string) => {
    if (!this.wildcardRoute) return;
    this.boundWildcardSlug = this.wildcardRoute.slug;
    this.model = suffix === '' ? this.wildcardRoute.slug : `${this.wildcardPrefix}${suffix}`;
    if (this.validationField === 'wildcardSuffix' || this.validationField === 'model') {
      this.validationError = '';
      this.validationField = null;
    }
  };

  private seedCompareRoutes() {
    if (this.routes.isPending) return;
    const slugs = orderCompareRouteSlugs(
      (this.routes.data ?? []).map((route) => route.slug),
      this.model
    );
    untrack(() => this.compare.seedRoutes(slugs));
  }

  appendMessage = (role: PlaygroundMessage['role'] = 'user', content = '') => {
    this.messages = [...this.messages, { role, content }];
  };

  updateMessage = (index: number, patch: Partial<PlaygroundMessage>) => {
    this.messages = this.messages.map((msg, i) => {
      if (i !== index) return msg;
      const updated = { ...msg, ...patch };
      if (updated.role !== 'user' && updated.attachments?.length) {
        delete updated.attachments;
      }
      if (updated.role !== 'tool' && updated.tool_call_id !== undefined) {
        delete updated.tool_call_id;
      }
      if (updated.role !== 'assistant' && updated.tool_calls !== undefined) {
        delete updated.tool_calls;
      }
      return updated;
    });
  };

  addTool = (tool: PlaygroundTool): boolean => {
    const parsed = parseTools(this.toolsJson);
    if (!parsed.ok) return false;
    const next = [...(parsed.value ?? []), tool];
    this.toolsJson = JSON.stringify(next, null, 2);
    if (this.validationField === 'toolsJson' || this.validationField === 'toolChoice') {
      this.validationError = '';
      this.validationField = null;
    }
    return true;
  };

  removeTool = (index: number) => {
    const parsed = parseTools(this.toolsJson);
    if (!parsed.ok || !parsed.value) return;
    const removed = parsed.value[index];
    const next = parsed.value.filter((_, i) => i !== index);
    this.toolsJson = next.length > 0 ? JSON.stringify(next, null, 2) : '';
    if (removed && this.toolChoice === `tool:${removed.name}` && !next.some((tool) => tool.name === removed.name)) {
      this.toolChoice = 'auto';
    }
  };

  addInputAttachments = (attachments: readonly PlaygroundImageAttachment[]): boolean => {
    if (attachments.length === 0) return true;
    this.attachmentError = '';
    const next = [...this.inputAttachments, ...attachments];
    const check = validateMultimodalPayloadBudget(this.messages, this.input, next);
    if (!check.ok) {
      this.attachmentError = check.error;
      return false;
    }
    this.inputAttachments = next;
    return true;
  };

  removeInputAttachment = (index: number) => {
    this.attachmentError = '';
    this.inputAttachments = this.inputAttachments.filter((_, i) => i !== index);
  };

  addMessageAttachments = (messageIndex: number, attachments: readonly PlaygroundImageAttachment[]): boolean => {
    if (attachments.length === 0) return true;
    const target = this.messages[messageIndex];
    if (!target || target.role !== 'user') {
      this.attachmentError = 'Image attachments are supported on user turns only.';
      return false;
    }
    this.attachmentError = '';
    const nextMessages = this.messages.map((msg, i) =>
      i === messageIndex ? { ...msg, attachments: [...(msg.attachments ?? []), ...attachments] } : msg
    );
    const check = validateMultimodalPayloadBudget(nextMessages, this.input, this.inputAttachments);
    if (!check.ok) {
      this.attachmentError = check.error;
      return false;
    }
    this.messages = nextMessages;
    return true;
  };

  removeMessageAttachment = (messageIndex: number, attachmentIndex: number) => {
    this.attachmentError = '';
    this.messages = this.messages.map((msg, i) => {
      if (i !== messageIndex || !msg.attachments?.length) return msg;
      const next = msg.attachments.filter((_, idx) => idx !== attachmentIndex);
      if (next.length === 0) {
        const rest = { ...msg };
        delete rest.attachments;
        return rest;
      }
      return { ...msg, attachments: next };
    });
  };

  removeMessage = (index: number) => {
    this.messages = this.messages.filter((_, i) => i !== index);
  };

  clearThread = () => {
    this.submitEpoch += 1;
    this.messages = [];
    this.standardToolResults = [];
    this.execution.clear();
    this.evaluationContext = null;
  };

  applyTemplate = (key: string) => {
    this.templateKey = key;
    const template = templateFor(key);
    if (!template) return;
    this.operation = template.operation;
    if (template.surface) this.surface = template.surface;
    this.nativeDialect = template.nativeDialect ?? '';
    this.inspectDialect = template.inspectDialect ?? '';
    this.rawJson = JSON.stringify(template.request, null, 2);
  };

  toggleStream = (enabled: boolean) => {
    this.streamCapability.toggle(enabled);
  };

  cancelStream = () => {
    this.execution.cancelStream();
  };

  cancel = () => {
    this.execution.cancel();
  };

  clearResult = () => {
    this.submitEpoch += 1;
    this.execution.clear();
    this.evaluationContext = null;
    this.messages = [];
    this.standardToolResults = [];
  };

  toggleMcpServer = (id: string) => {
    this.selectedMcpServerIds = this.selectedMcpServerIds.includes(id)
      ? this.selectedMcpServerIds.filter((item) => item !== id)
      : [...this.selectedMcpServerIds, id];
  };

  toggleToolset = (id: string) => {
    this.selectedToolsetIds = this.selectedToolsetIds.includes(id)
      ? this.selectedToolsetIds.filter((item) => item !== id)
      : [...this.selectedToolsetIds, id];
  };

  approveToolsAndRerun = async (toolNames: string[]) => {
    const previous = this.execution.completedRequest;
    if (!previous || previous.tool_execution_mode !== 'live' || this.running) return;
    const merged = [...(previous.approved_tools ?? []), ...toolNames];
    const nextApproved = merged.filter((name, index) => merged.indexOf(name) === index);
    const epoch = ++this.submitEpoch;
    const nextRequest = { ...previous, approved_tools: nextApproved };
    const result = await this.execution.run(nextRequest, Boolean(nextRequest.stream));
    if (epoch !== this.submitEpoch) return;
    if (this.composer !== 'advanced' && result.ok && result.assistantText) {
      this.messages = [...this.messages, { role: 'assistant', content: result.assistantText }];
    }
  };

  selectStrictTurn = (index: number) => {
    this.execution.selectStrictTurn(index);
  };

  continueStrict = async () => {
    await this.execution.continueStrict(this.publicApiKey);
  };

  recoverStrict = async () => {
    await this.execution.recoverStrict(this.publicApiKey);
  };

  explain = () => this.inspection.explain();

  private failValidation(error: string, field: PlaygroundValidationField | null) {
    this.validationError = error;
    this.validationField = field;
  }

  private basicValidationField(): PlaygroundValidationField | null {
    const hasMessages = this.messages.some(
      (m) =>
        m.content.trim() !== '' ||
        (m.attachments?.length ?? 0) > 0 ||
        (m.role === 'assistant' && (m.tool_calls?.length ?? 0) > 0)
    );
    if (!hasMessages && !this.input.trim() && this.inputAttachments.length === 0) return 'input';
    if (!parseTemperature(this.temperature).ok) return 'temperature';
    if (!parseTopP(this.topP).ok) return 'topP';
    if (!parseMaxOutputTokens(this.maxOutputTokens).ok) return 'maxOutputTokens';
    if (this.mode === 'tools') {
      if (this.plan.kind === 'strict' || this.toolSource === 'inline') {
        const parsed = parseTools(this.toolsJson);
        if (!parsed.ok) return 'toolsJson';
        if (!parseToolChoice(this.toolChoice, parsed.value).ok) return 'toolChoice';
      } else {
        if (this.toolSource === 'mcp_servers' && this.selectedMcpServerIds.length === 0) return 'mcpTools';
        if (this.toolSource === 'toolsets' && this.selectedToolsetIds.length === 0) return 'mcpTools';
        if (!parseMaxIterations(this.maxIterations).ok || !parseMaxToolCalls(this.maxToolCalls).ok) return 'runLimits';
      }
    }
    if (this.mode === 'structured' && this.responseFormat === 'json_schema' && !parseResponseSchema(this.schemaJson).ok)
      return 'schemaJson';
    return null;
  }

  continueToolCalls = async () => {
    if (this.running || this.composer === 'advanced' || this.plan.kind !== 'composer') return;
    const calls = this.execution.lastResponse?.tool_calls ?? this.mutation.data?.tool_calls ?? [];
    if (calls.length === 0) return;
    if (calls.some((_, index) => !(this.standardToolResults[index] ?? '').trim())) return;

    this.validationError = '';
    this.validationField = null;
    this.inspection.clearRun();

    const route = this.model.trim();
    if (!route) {
      this.failValidation('Enter an active route slug.', 'model');
      return;
    }
    if (this.streamEnabled && this.streamCheck !== 'ok') {
      this.failValidation('Streaming has not been verified as available for this route.', 'stream');
      return;
    }

    const toolTurns: PlaygroundMessage[] = calls.map((call, index) => ({
      role: 'tool',
      tool_call_id: call.id,
      content: this.standardToolResults[index] ?? ''
    }));
    const nextMessages = [...this.messages, ...toolTurns];
    const renderedMessages = this.promptLibrary.renderMessages(nextMessages);
    const renderedSystem = this.promptLibrary.renderText(this.systemPrompt);

    const built = buildPlaygroundRequest({
      model: route,
      input: '',
      system: renderedSystem,
      messages: renderedMessages,
      mode: this.mode,
      temperature: this.temperature,
      topP: this.topP,
      maxOutputTokens: this.maxOutputTokens,
      toolsJson: this.toolsJson,
      toolChoice: this.toolChoice,
      responseFormat: this.responseFormat,
      schemaJson: this.schemaJson,
      advanced: false,
      surface: this.surface,
      operation: this.activeOperation,
      routing: this.routing,
      rawJson: this.rawJson,
      stream: this.streamEnabled
    });
    if (!built.ok) {
      const field: PlaygroundValidationField | null = !parseRoutingPreferences(this.routing).ok
        ? null
        : this.basicValidationField();
      this.failValidation(built.error, field);
      return;
    }

    const epoch = ++this.submitEpoch;
    const prevMessages = this.messages;
    this.messages = nextMessages;

    const result = await this.execution.run(built.value, this.streamEnabled);
    if (epoch !== this.submitEpoch) return;
    if (!result.ok) {
      this.messages = prevMessages;
      return;
    }
    const nextCalls = result.response?.tool_calls ?? [];
    if (result.assistantText || nextCalls.length > 0) {
      this.messages = [
        ...this.messages,
        { role: 'assistant', content: result.assistantText, ...(nextCalls.length > 0 ? { tool_calls: nextCalls } : {}) }
      ];
    }
    this.standardToolResults = nextCalls.map(() => '');
  };

  submit = async (event: SubmitEvent) => {
    event.preventDefault();
    this.validationError = '';
    this.validationField = null;
    this.inspection.clearRun();
    const route = this.model.trim();
    if (!route) {
      this.failValidation('Enter an active route slug.', 'model');
      return;
    }
    if (this.wildcardRoute) {
      const suffixCheck = validateWildcardSuffix(this.routes.data ?? [], this.wildcardRoute.slug, this.wildcardSuffix);
      if (!suffixCheck.ok) {
        this.failValidation(suffixCheck.error, 'wildcardSuffix');
        return;
      }
    } else if (isWildcardRouteSlug(route)) {
      this.failValidation(`Replace the trailing * in ${route} with a concrete model suffix before running.`, 'model');
      return;
    }
    const plan = this.plan;
    if (plan.submissionError) {
      const field: PlaygroundValidationField | null =
        this.composer === 'advanced' && !this.operationKnown
          ? 'operation'
          : plan.kind === 'native' && !plan.dialect
            ? 'nativeDialect'
            : !this.publicApiKey.trim() && (plan.kind === 'strict' || plan.kind === 'native' || plan.kind === 'audio')
              ? 'publicApiKey'
              : plan.kind === 'audio' && !this.audioFiles?.[0]
                ? 'audioFile'
                : null;
      this.failValidation(plan.submissionError, field);
      return;
    }
    if (plan.kind === 'native') {
      await this.execution.runNative(plan.operation, plan.dialect, route, this.publicApiKey, this.rawJson);
      return;
    }
    if (plan.kind === 'audio') {
      const file = this.audioFiles?.[0];
      if (!file) {
        this.failValidation('Choose an audio file to translate.', 'audioFile');
        return;
      }
      await this.execution.runAudio(
        route,
        this.publicApiKey,
        file,
        this.audioPrompt,
        this.audioTemperature,
        this.audioFormat
      );
      return;
    }
    const isAdvanced = this.composer === 'advanced';
    if (!isAdvanced) {
      const variableError = this.promptLibrary.validateVariables();
      if (variableError) {
        this.failValidation(variableError, 'variables');
        return;
      }
    }
    const messages = composeMessages(this.messages, this.input, this.inputAttachments);
    const renderedMessages = isAdvanced ? messages : this.promptLibrary.renderMessages(messages);
    const renderedSystem = isAdvanced ? this.systemPrompt : this.promptLibrary.renderText(this.systemPrompt);
    const renderedInput = isAdvanced ? this.input : this.promptLibrary.renderText(this.input);
    const basic = {
      model: route,
      input: renderedInput,
      inputAttachments: this.inputAttachments.length > 0 ? this.inputAttachments : undefined,
      system: renderedSystem,
      messages: this.messages.length ? renderedMessages : undefined,
      mode: this.mode,
      temperature: this.temperature,
      topP: this.topP,
      maxOutputTokens: this.maxOutputTokens,
      toolsJson: this.toolsJson,
      toolChoice: this.toolChoice,
      responseFormat: this.responseFormat,
      toolSource: plan.kind === 'strict' ? ('inline' as const) : this.toolSource,
      selectedMcpServerIds: this.selectedMcpServerIds,
      selectedToolsetIds: this.selectedToolsetIds,
      toolExecutionMode: this.toolExecutionMode,
      maxIterations: this.maxIterations,
      maxToolCalls: this.maxToolCalls,
      schemaJson: this.schemaJson
    };

    if (plan.kind === 'strict') {
      const built = isAdvanced ? nativeChatRequest(this.rawJson, route) : buildStrictBasicRequest(basic);
      if (!built.ok) {
        this.failValidation(built.error, isAdvanced ? 'rawJson' : this.basicValidationField());
        return;
      }
      await this.execution.runStrictFirst(route, this.publicApiKey, built.value);
      return;
    }
    if (this.streamEnabled && this.streamCheck !== 'ok') {
      this.failValidation('Streaming has not been verified as available for this route.', 'stream');
      return;
    }

    const built = buildPlaygroundRequest({
      ...basic,
      advanced: isAdvanced,
      surface: this.surface,
      operation: this.activeOperation,
      routing: this.routing,
      rawJson: this.rawJson,
      stream: this.streamEnabled
    });
    if (!built.ok) {
      const field: PlaygroundValidationField | null = !parseRoutingPreferences(this.routing).ok
        ? null
        : plan.kind === 'composer' && plan.advanced
          ? 'rawJson'
          : this.basicValidationField();
      this.failValidation(built.error, field);
      return;
    }

    const epoch = ++this.submitEpoch;
    this.evaluationContext = {
      projectId:
        (!isAdvanced && this.promptLibrary.loadedPublication?.project_id) ||
        this.selectedRoute?.project_id ||
        undefined,
      variables: isAdvanced ? {} : this.promptLibrary.exportVariableValues()
    };
    let pendingTurn: PlaygroundMessage | undefined;
    if (!isAdvanced && (this.input.trim() || this.inputAttachments.length > 0)) {
      this.messages = messages;
      pendingTurn = this.messages.at(-1);
      this.input = '';
      this.inputAttachments = [];
      this.attachmentError = '';
    }

    const result = await this.execution.run(built.value, this.streamEnabled);
    if (epoch !== this.submitEpoch) return;
    if (!isAdvanced && !result.ok) {
      if (pendingTurn && this.messages.includes(pendingTurn)) {
        this.messages = this.messages.filter((message) => message !== pendingTurn);
        if (!this.input && this.inputAttachments.length === 0) {
          this.input = pendingTurn.content;
          this.inputAttachments = pendingTurn.attachments ? [...pendingTurn.attachments] : [];
        }
      }
      return;
    }
    if (!isAdvanced && result.ok) {
      const toolCalls = result.response?.tool_executions?.length ? [] : (result.response?.tool_calls ?? []);
      if (result.assistantText || toolCalls.length > 0) {
        this.messages = [
          ...this.messages,
          {
            role: 'assistant',
            content: result.assistantText,
            ...(toolCalls.length > 0 ? { tool_calls: toolCalls } : {})
          }
        ];
      }
      this.standardToolResults = toolCalls.map(() => '');
    }
  };

  exportSnapshot = (): PlaygroundSessionSnapshot => ({
    viewMode: this.viewMode,
    composer: this.composer,
    mode: this.mode,
    operation: this.operation,
    surface: this.surface,
    model: this.model,
    input: this.input,
    inputAttachments: this.inputAttachments.map((att) => ({ ...att })),
    systemPrompt: this.systemPrompt,
    messages: this.messages.map(cloneMessage),
    rawJson: this.rawJson,
    templateKey: this.templateKey,
    nativeDialect: this.nativeDialect,
    inspectDialect: this.inspectDialect,
    temperature: this.temperature,
    topP: this.topP,
    maxOutputTokens: this.maxOutputTokens,
    routing: this.routing,
    toolsJson: this.toolsJson,
    toolChoice: this.toolChoice,
    responseFormat: this.responseFormat,
    toolSource: this.toolSource,
    selectedMcpServerIds: [...this.selectedMcpServerIds],
    selectedToolsetIds: [...this.selectedToolsetIds],
    toolExecutionMode: this.toolExecutionMode,
    maxIterations: this.maxIterations,
    maxToolCalls: this.maxToolCalls,
    schemaJson: this.schemaJson,
    audioPrompt: this.audioPrompt,
    audioTemperature: this.audioTemperature,
    audioFormat: this.audioFormat,
    compare: this.compare.exportSnapshot()
  });

  private isSnapshotNonEmpty(snapshot: PlaygroundSessionSnapshot): boolean {
    if (snapshot.messages.length > 0) return true;
    if (snapshot.input.trim() !== '' || snapshot.inputAttachments.length > 0) return true;
    if (snapshot.systemPrompt.trim() !== '') return true;
    if (snapshot.model.trim() !== '') return true;
    if (snapshot.viewMode === 'compare') return true;
    if (snapshot.composer === 'advanced' || snapshot.mode !== 'text' || snapshot.surface !== 'openai') return true;
    if (snapshot.temperature.trim() !== '' || snapshot.topP.trim() !== '' || snapshot.maxOutputTokens.trim() !== '') {
      return true;
    }
    if (snapshot.routing.trim() !== '' && snapshot.routing.trim() !== '{}') return true;
    if (snapshot.selectedMcpServerIds.length > 0 || snapshot.selectedToolsetIds.length > 0) return true;
    if (
      snapshot.compare.followUpInput.trim() !== '' ||
      snapshot.compare.lanes.some((lane) => lane.model.trim() !== '' || lane.messages.length > 0)
    ) {
      return true;
    }
    return false;
  }

  applySnapshot = (snapshot: PlaygroundSessionSnapshot) => {
    this.submitEpoch += 1;
    this.publicApiKey = '';
    this.audioFiles = undefined;
    this.execution.clear();
    this.evaluationContext = null;
    this.validationError = '';
    this.validationField = null;
    this.attachmentError = '';
    this.standardToolResults = [];
    this.boundWildcardSlug = null;
    this.inspection.reset();

    this.viewMode = snapshot.viewMode === 'compare' ? 'compare' : 'single';
    this.composer = snapshot.composer === 'advanced' ? 'advanced' : 'basic';
    this.mode = snapshot.mode;
    this.operation = snapshot.operation;
    this.surface = snapshot.surface;
    this.model = snapshot.model;
    this.input = snapshot.input;
    this.inputAttachments = snapshot.inputAttachments.map((att) => ({ ...att }));
    this.systemPrompt = snapshot.systemPrompt;
    this.messages = snapshot.messages.map(cloneMessage);
    this.rawJson = snapshot.rawJson;
    this.templateKey = snapshot.templateKey;
    this.nativeDialect = snapshot.nativeDialect;
    this.inspectDialect = snapshot.inspectDialect;
    this.temperature = snapshot.temperature;
    this.topP = snapshot.topP;
    this.maxOutputTokens = snapshot.maxOutputTokens;
    this.routingPreferences = snapshot.routing || '{}';
    this.toolsJson = snapshot.toolsJson;
    this.toolChoice = snapshot.toolChoice;
    this.responseFormat = snapshot.responseFormat;
    this.toolSource = snapshot.toolSource;
    this.selectedMcpServerIds = [...snapshot.selectedMcpServerIds];
    this.selectedToolsetIds = [...snapshot.selectedToolsetIds];
    this.toolExecutionMode = snapshot.toolExecutionMode;
    this.maxIterations = snapshot.maxIterations;
    this.maxToolCalls = snapshot.maxToolCalls;
    this.schemaJson = snapshot.schemaJson;
    this.audioPrompt = snapshot.audioPrompt;
    this.audioTemperature = snapshot.audioTemperature;
    this.audioFormat = snapshot.audioFormat;
    this.compare.restoreSnapshot(snapshot.compare);
  };

  resetToBlank = () => {
    this.submitEpoch += 1;
    this.publicApiKey = '';
    this.audioFiles = undefined;
    this.execution.clear();
    this.evaluationContext = null;
    this.validationError = '';
    this.validationField = null;
    this.attachmentError = '';
    this.standardToolResults = [];
    this.boundWildcardSlug = null;
    this.replayRequestId = null;
    this.replayLoading = false;
    this.replayLoaded = false;
    this.replayError = '';
    this.inspection.reset();

    this.viewMode = 'single';
    this.composer = 'basic';
    this.mode = 'text';
    this.operation = 'generation';
    this.surface = 'openai';
    this.model = '';
    this.input = '';
    this.inputAttachments = [];
    this.systemPrompt = '';
    this.messages = [];
    this.rawJson = JSON.stringify(playgroundTemplates[0].request, null, 2);
    this.templateKey = playgroundTemplates[0].key;
    this.nativeDialect = '';
    this.inspectDialect = '';
    this.temperature = '';
    this.topP = '';
    this.maxOutputTokens = '';
    this.routingPreferences = '{}';
    this.toolsJson = defaultToolsJson;
    this.toolChoice = 'auto';
    this.responseFormat = 'json_schema';
    this.toolSource = 'inline';
    this.selectedMcpServerIds = [];
    this.selectedToolsetIds = [];
    this.toolExecutionMode = 'validate';
    this.maxIterations = '5';
    this.maxToolCalls = '16';
    this.schemaJson = defaultSchemaJson;
    this.audioPrompt = '';
    this.audioTemperature = '';
    this.audioFormat = 'json';
    this.compare.resetToBlank();
  };

  exportPresetParams = (): PlaygroundPresetParams => ({
    surface: this.surface,
    mode: this.mode,
    temperature: this.temperature,
    topP: this.topP,
    maxOutputTokens: this.maxOutputTokens,
    routing: this.routing,
    responseFormat: this.responseFormat,
    schemaJson: this.schemaJson,
    toolsJson: this.toolsJson,
    toolChoice: this.toolChoice,
    toolSource: this.toolSource,
    selectedMcpServerIds: [...this.selectedMcpServerIds],
    selectedToolsetIds: [...this.selectedToolsetIds],
    toolExecutionMode: this.toolExecutionMode,
    maxIterations: this.maxIterations,
    maxToolCalls: this.maxToolCalls
  });

  applyPresetParams = (params: PlaygroundPresetParams) => {
    this.surface = params.surface;
    this.mode = params.mode;
    this.temperature = params.temperature;
    this.topP = params.topP;
    this.maxOutputTokens = params.maxOutputTokens;
    this.routing = params.routing || '{}';
    this.responseFormat = params.responseFormat;
    this.schemaJson = params.schemaJson;
    this.toolsJson = params.toolsJson;
    this.toolChoice = params.toolChoice;
    this.toolSource = params.toolSource;
    this.selectedMcpServerIds = [...params.selectedMcpServerIds];
    this.selectedToolsetIds = [...params.selectedToolsetIds];
    this.toolExecutionMode = params.toolExecutionMode;
    this.maxIterations = params.maxIterations;
    this.maxToolCalls = params.maxToolCalls;
  };

  constructor(initial?: string | PlaygroundInitialParams) {
    const searchParams = page.url?.searchParams;
    const explicit = typeof initial === 'string' ? { route: initial } : initial;
    const rawParams: PlaygroundInitialParams = {
      route: explicit?.route || searchParams?.get('route') || searchParams?.get('model') || '',
      surface: explicit?.surface || searchParams?.get('surface') || '',
      operation: explicit?.operation || searchParams?.get('operation') || '',
      prompt: explicit?.prompt || searchParams?.get('prompt') || '',
      revision: explicit?.revision || searchParams?.get('revision') || '',
      replayRequestId: explicit?.replayRequestId || searchParams?.get('replay_request_id') || ''
    };
    const explicitLaunch = hasExplicitPlaygroundParams(rawParams);
    const hydrated = resolvePlaygroundInitialParams(rawParams);

    if (hydrated.route) {
      this.model = hydrated.route;
    }
    this.composer = hydrated.composer;
    if (hydrated.templateKey) {
      this.applyTemplate(hydrated.templateKey);
    }
    this.operation = hydrated.operation;
    this.surface = hydrated.surface;
    if (hydrated.prompt) {
      void this.promptLibrary.loadPrompt(hydrated.prompt, hydrated.revision || undefined);
    }
    if (hydrated.replayRequestId) {
      void this.loadReplayRequest(hydrated.replayRequestId);
    }

    this.history = new PlaygroundHistoryState({
      readSnapshot: this.exportSnapshot,
      applySnapshot: this.applySnapshot,
      resetToBlank: this.resetToBlank,
      readPresetParams: this.exportPresetParams,
      applyPresetParams: this.applyPresetParams,
      hasExplicitLaunchParams: explicitLaunch
    });

    $effect(() => {
      const snapshot = this.exportSnapshot();
      const nonEmpty = this.isSnapshotNonEmpty(snapshot);
      untrack(() => {
        this.history.saveActiveSnapshot(snapshot, nonEmpty);
      });
    });

    $effect(() => {
      void this.model;
      void this.surface;
      void this.activeOperation;
      this.streamCapability.disable();
    });

    $effect(() => {
      if (
        this.viewMode === 'single' &&
        ((this.activeOperation !== 'generation' && this.activeOperation !== 'token_count') ||
          (this.strictSelected && this.activeOperation === 'generation')) &&
        this.surface !== 'openai'
      ) {
        this.surface = 'openai';
      }
    });

    $effect(() => {
      if (this.viewMode === 'compare') this.seedCompareRoutes();
    });

    $effect(() => {
      if (this.toolChoice.startsWith('tool:')) {
        const selectedName = this.toolChoice.slice(5);
        if (!this.parsedTools.some((tool) => tool.name === selectedName)) {
          this.toolChoice = 'auto';
        }
      }
    });

    onDestroy(() => {
      this.publicApiKey = '';
      this.replayController?.abort();
      this.replayController = null;
      this.streamCapability.cancel();
      this.execution.cancel();
      this.compare.cancelAll();
    });
  }

  async loadReplayRequest(requestId: string): Promise<void> {
    const trimmed = requestId.trim();
    if (!trimmed) return;
    this.replayController?.abort();
    const controller = new AbortController();
    this.replayController = controller;
    const isCurrent = this.capturePrincipal();
    this.replayRequestId = trimmed;
    this.replayLoading = true;
    this.replayLoaded = false;
    this.replayError = '';
    try {
      const payload = await getRequestPayload(trimmed, controller.signal);
      if (controller.signal.aborted || !isCurrent()) return;
      const fields = extractReplayFields(payload);
      this.systemPrompt = fields.systemPrompt;
      this.messages = fields.messages;
      this.input = fields.input;
      this.inputAttachments = [];
      this.attachmentError = '';
      if (fields.rawJson) {
        this.rawJson = fields.rawJson;
      }
      if (fields.temperature !== undefined) this.temperature = fields.temperature;
      if (fields.topP !== undefined) this.topP = fields.topP;
      if (fields.maxOutputTokens !== undefined) this.maxOutputTokens = fields.maxOutputTokens;
      this.replayLoaded = true;
    } catch (err) {
      if (controller.signal.aborted || !isCurrent()) return;
      this.replayError = errorMessage(
        err,
        'Captured payload is unavailable or expired; loaded route and operation metadata instead.'
      );
    } finally {
      if (!controller.signal.aborted && isCurrent()) {
        this.replayLoading = false;
      }
    }
  }
}
