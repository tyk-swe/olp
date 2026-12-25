import { page } from '$app/state';
import { createQuery } from '@tanstack/svelte-query';
import { onDestroy } from 'svelte';
import { selectActiveRoutes, routeQueries } from '#lib/domain/routes/api.js';
import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
import { playgroundTemplates, templateFor, type PlaygroundOperation } from '#lib/requestTemplates.js';
import type { PlaygroundMessage } from './api';
import type { TranslationFormat } from './audioTranslation';
import { nativeChatRequest } from './browserContinuation';
import { CompareState } from './compareState.svelte';
import { PlaygroundExecution } from './playgroundExecution.svelte';
import { PlaygroundInspection } from './playgroundInspection.svelte';
import { resolvePlaygroundPlan, type Composer, type Mode, type PlaygroundSurface } from './playgroundPlan';
import { resolvePlaygroundInitialParams, type PlaygroundInitialParams } from './playgroundParams';
import { StreamCapabilityCheck } from './streamCapability.svelte';
import {
  buildPlaygroundRequest,
  buildStrictBasicRequest,
  parseMaxOutputTokens,
  parseResponseSchema,
  parseRoutingPreferences,
  parseTemperature,
  parseTools,
  parseTopP
} from './validation';

export type PlaygroundValidationField =
  | 'model'
  | 'operation'
  | 'nativeDialect'
  | 'publicApiKey'
  | 'audioFile'
  | 'temperature'
  | 'topP'
  | 'maxOutputTokens'
  | 'input'
  | 'toolsJson'
  | 'schemaJson'
  | 'rawJson'
  | 'stream';

export type PlaygroundViewMode = 'single' | 'compare';

export function orderCompareRouteSlugs(routes: readonly string[], activeModel: string): string[] {
  const ordered: string[] = [];
  const active = activeModel.trim();
  if (active) {
    ordered.push(active);
  }
  for (const slug of routes) {
    const trimmed = slug.trim();
    if (!trimmed || ordered.includes(trimmed)) continue;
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
  schemaJson = $state(defaultSchemaJson);
  publicApiKey = $state('');
  audioFiles = $state.raw<FileList | undefined>(undefined);
  audioPrompt = $state('');
  audioTemperature = $state('');
  audioFormat = $state<TranslationFormat>('json');
  validationError = $state('');
  validationField = $state<PlaygroundValidationField | null>(null);

  routes = createQuery(() => ({ ...routeQueries.all(), select: selectActiveRoutes }));
  selectedRoute = $derived((this.routes.data ?? []).find((route) => route.slug === this.model.trim()));
  strictSelected = $derived(this.selectedRoute?.latest_revision?.fidelity?.mode === 'strict');
  routeOperations = $derived(this.selectedRoute?.latest_revision?.operations ?? null);
  activeOperation = $derived<PlaygroundOperation>(this.composer === 'advanced' ? this.operation : 'generation');
  operationKnown = $derived(this.routeOperations == null || this.routeOperations.includes(this.activeOperation));

  private submitEpoch = 0;

  private readonly capturePrincipal = usePrincipalLifetime(() => {
    this.submitEpoch += 1;
    this.publicApiKey = '';
    this.streamCapability.reset();
    this.execution.resetForPrincipalChange();
    this.compare.resetForPrincipalChange();
    this.messages = [];
    this.validationError = '';
    this.validationField = null;
    this.inspection.reset();
  });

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
      stream: this.compare.streamEnabled
    }),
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
    if (mode === 'compare') {
      const slugs = orderCompareRouteSlugs(
        (this.routes.data ?? []).map((route) => route.slug),
        this.model
      );
      this.compare.seedRoutes(slugs);
    }
  };

  appendMessage = (role: PlaygroundMessage['role'] = 'user', content = '') => {
    this.messages = [...this.messages, { role, content }];
  };

  updateMessage = (index: number, patch: Partial<PlaygroundMessage>) => {
    this.messages = this.messages.map((msg, i) => (i === index ? { ...msg, ...patch } : msg));
  };

  removeMessage = (index: number) => {
    this.messages = this.messages.filter((_, i) => i !== index);
  };

  clearThread = () => {
    this.submitEpoch += 1;
    this.messages = [];
    this.execution.clear();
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
    this.messages = [];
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
    const hasMessages = this.messages.some((m) => m.content.trim() !== '');
    if (!hasMessages && !this.input.trim()) return 'input';
    if (!parseTemperature(this.temperature).ok) return 'temperature';
    if (!parseTopP(this.topP).ok) return 'topP';
    if (!parseMaxOutputTokens(this.maxOutputTokens).ok) return 'maxOutputTokens';
    if (this.mode === 'tools' && !parseTools(this.toolsJson).ok) return 'toolsJson';
    if (this.mode === 'structured' && !parseResponseSchema(this.schemaJson).ok) return 'schemaJson';
    return null;
  }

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
    if (plan.kind === 'strict') {
      const built =
        this.composer === 'advanced'
          ? nativeChatRequest(this.rawJson, route)
          : buildStrictBasicRequest({
              model: route,
              input: this.input,
              mode: this.mode,
              temperature: this.temperature,
              maxOutputTokens: this.maxOutputTokens,
              toolsJson: this.toolsJson,
              schemaJson: this.schemaJson
            });
      if (!built.ok) {
        this.failValidation(built.error, this.composer === 'advanced' ? 'rawJson' : this.basicValidationField());
        return;
      }
      await this.execution.runStrictFirst(route, this.publicApiKey, built.value);
      return;
    }
    if (this.streamEnabled && this.streamCheck !== 'ok') {
      this.failValidation('Streaming has not been verified as available for this route.', 'stream');
      return;
    }

    const isAdvanced = plan.kind === 'composer' && plan.advanced;
    const trimmedInput = this.input.trim();
    const cleanedHistory = this.messages.filter((m) => m.content.trim() !== '');
    const useMessages = !isAdvanced && cleanedHistory.length > 0;
    const outboundMessages: PlaygroundMessage[] | undefined = useMessages
      ? trimmedInput
        ? [...cleanedHistory, { role: 'user', content: this.input }]
        : cleanedHistory
      : undefined;

    const built = buildPlaygroundRequest({
      advanced: isAdvanced,
      model: route,
      surface: this.surface,
      operation: this.activeOperation,
      routing: this.routing,
      rawJson: this.rawJson,
      input: this.input,
      system: this.systemPrompt,
      messages: outboundMessages,
      mode: this.mode,
      temperature: this.temperature,
      topP: this.topP,
      maxOutputTokens: this.maxOutputTokens,
      toolsJson: this.toolsJson,
      schemaJson: this.schemaJson,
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
    const userTurnContent = !isAdvanced && trimmedInput ? this.input : null;
    if (!isAdvanced && userTurnContent !== null) {
      this.messages = [...cleanedHistory, { role: 'user', content: userTurnContent }];
      this.input = '';
    }

    const result = await this.execution.run(built.value, this.streamEnabled);
    if (epoch !== this.submitEpoch) return;
    if (!isAdvanced && !result.ok) {
      if (userTurnContent !== null) {
        const last = this.messages.at(-1);
        if (
          this.messages.length === cleanedHistory.length + 1 &&
          last?.role === 'user' &&
          last.content === userTurnContent
        ) {
          this.messages = cleanedHistory;
        }
        if (!this.input) {
          this.input = userTurnContent;
        }
      }
      return;
    }
    if (!isAdvanced && result.ok && result.assistantText) {
      this.messages = [...this.messages, { role: 'assistant', content: result.assistantText }];
    }
  };

  constructor(initial?: string | PlaygroundInitialParams) {
    const searchParams = page.url?.searchParams;
    const explicit = typeof initial === 'string' ? { route: initial } : initial;
    const hydrated = resolvePlaygroundInitialParams({
      route: explicit?.route || searchParams?.get('route') || searchParams?.get('model') || '',
      surface: explicit?.surface || searchParams?.get('surface') || '',
      operation: explicit?.operation || searchParams?.get('operation') || ''
    });

    if (hydrated.route) {
      this.model = hydrated.route;
    }
    this.composer = hydrated.composer;
    if (hydrated.templateKey) {
      this.applyTemplate(hydrated.templateKey);
    }
    this.operation = hydrated.operation;
    this.surface = hydrated.surface;

    $effect(() => {
      void this.model;
      void this.surface;
      void this.activeOperation;
      this.streamCapability.disable();
    });

    $effect(() => {
      if (
        ((this.activeOperation !== 'generation' && this.activeOperation !== 'token_count') ||
          (this.strictSelected && this.activeOperation === 'generation')) &&
        this.surface !== 'openai'
      ) {
        this.surface = 'openai';
      }
    });

    $effect(() => {
      if (this.viewMode === 'compare' && this.routes.data?.length) {
        this.compare.seedRoutes(
          orderCompareRouteSlugs(
            this.routes.data.map((route) => route.slug),
            this.model
          )
        );
      }
    });

    onDestroy(() => {
      this.publicApiKey = '';
      this.streamCapability.cancel();
      this.execution.cancel();
      this.compare.cancelAll();
    });
  }
}
