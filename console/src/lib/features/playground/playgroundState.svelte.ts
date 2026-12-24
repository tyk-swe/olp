import { page } from '$app/state';
import { createQuery } from '@tanstack/svelte-query';
import { onDestroy } from 'svelte';
import { selectActiveRoutes, routeQueries } from '#lib/domain/routes/api.js';
import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
import { playgroundTemplates, templateFor, type PlaygroundOperation } from '#lib/requestTemplates.js';
import type { TranslationFormat } from './audioTranslation';
import { nativeChatRequest } from './browserContinuation';
import { PlaygroundExecution } from './playgroundExecution.svelte';
import { PlaygroundInspection } from './playgroundInspection.svelte';
import { resolvePlaygroundPlan, type Composer, type Mode, type PlaygroundSurface } from './playgroundPlan';
import { StreamCapabilityCheck } from './streamCapability.svelte';
import {
  buildPlaygroundRequest,
  buildStrictBasicRequest,
  parseMaxOutputTokens,
  parseResponseSchema,
  parseRoutingPreferences,
  parseTemperature,
  parseTools
} from './validation';

export type PlaygroundValidationField =
  | 'model'
  | 'operation'
  | 'nativeDialect'
  | 'publicApiKey'
  | 'audioFile'
  | 'temperature'
  | 'maxOutputTokens'
  | 'input'
  | 'toolsJson'
  | 'schemaJson'
  | 'rawJson'
  | 'stream';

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

  mode = $state<Mode>('text');
  composer = $state<Composer>('basic');
  operation = $state<PlaygroundOperation>('generation');
  surface = $state<PlaygroundSurface>('openai');
  model = $state('');
  input = $state('');
  rawJson = $state(JSON.stringify(playgroundTemplates[0].request, null, 2));
  templateKey = $state(playgroundTemplates[0].key);
  nativeDialect = $state('');
  inspectDialect = $state('');
  temperature = $state('');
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

  private readonly capturePrincipal = usePrincipalLifetime(() => {
    this.publicApiKey = '';
    this.streamCapability.reset();
    this.execution.resetForPrincipalChange();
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
    return this.execution.hasOutput;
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
    this.execution.clear();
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
    if (!this.input.trim()) return 'input';
    if (!parseTemperature(this.temperature).ok) return 'temperature';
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
    const built = buildPlaygroundRequest({
      advanced: plan.kind === 'composer' && plan.advanced,
      model: route,
      surface: this.surface,
      operation: this.activeOperation,
      routing: this.routing,
      rawJson: this.rawJson,
      input: this.input,
      mode: this.mode,
      temperature: this.temperature,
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
    await this.execution.run(built.value, this.streamEnabled);
  };

  constructor(initialRoute?: string) {
    const requestedRoute = (initialRoute ?? page.url?.searchParams?.get('route') ?? '').trim();
    if (requestedRoute) {
      this.model = requestedRoute;
    }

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

    onDestroy(() => {
      this.publicApiKey = '';
      this.streamCapability.cancel();
      this.execution.cancel();
    });
  }
}
