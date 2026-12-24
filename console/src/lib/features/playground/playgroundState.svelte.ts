import { createQuery } from '@tanstack/svelte-query';
import { onDestroy } from 'svelte';
import { selectActiveRoutes, routeQueries } from '#lib/domain/routes/api.js';
import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
import { playgroundTemplates, templateFor, type PlaygroundOperation } from '#lib/requestTemplates.js';
import type { PlaygroundMessage } from './api';
import { CompareState } from './compareState.svelte';
import { PlaygroundExecution } from './playgroundExecution.svelte';
import { PlaygroundInspection } from './playgroundInspection.svelte';
import { resolvePlaygroundPlan, type Composer, type Mode, type PlaygroundSurface } from './playgroundPlan';
import { StreamCapabilityCheck } from './streamCapability.svelte';
import { buildPlaygroundRequest } from './validation';

export type PlaygroundViewMode = 'single' | 'compare';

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
  validationError = $state('');

  routes = createQuery(() => ({ ...routeQueries.all(), select: selectActiveRoutes }));
  selectedRoute = $derived((this.routes.data ?? []).find((route) => route.slug === this.model.trim()));
  strictSelected = $derived(this.selectedRoute?.latest_revision?.fidelity?.mode === 'strict');
  routeOperations = $derived(this.selectedRoute?.latest_revision?.operations ?? null);
  activeOperation = $derived<PlaygroundOperation>(this.composer === 'advanced' ? this.operation : 'generation');
  operationKnown = $derived(this.routeOperations == null || this.routeOperations.includes(this.activeOperation));

  private readonly capturePrincipal = usePrincipalLifetime(() => {
    this.streamCapability.reset();
    this.execution.resetForPrincipalChange();
    this.compare.resetForPrincipalChange();
    this.messages = [];
    this.validationError = '';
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
      operationKnown: this.operationKnown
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
  get hasOutput() {
    return this.execution.hasOutput || this.messages.length > 0;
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
      const slugs = (this.routes.data ?? []).map((route) => route.slug);
      if (this.model.trim() && !slugs.includes(this.model.trim())) {
        slugs.unshift(this.model.trim());
      }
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

  clearResult = () => {
    this.execution.clear();
    this.messages = [];
  };

  explain = () => this.inspection.explain();

  submit = async (event: SubmitEvent) => {
    event.preventDefault();
    this.validationError = '';
    this.inspection.clearRun();
    if (!this.model.trim()) {
      this.validationError = 'Enter an active route slug.';
      return;
    }
    const plan = this.plan;
    if (plan.submissionError) {
      this.validationError = plan.submissionError;
      return;
    }
    if (this.streamEnabled && this.streamCheck !== 'ok') {
      this.validationError = 'Streaming has not been verified as available for this route.';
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
      model: this.model,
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
      this.validationError = built.error;
      return;
    }

    const userTurnContent = !isAdvanced && trimmedInput ? this.input : null;
    if (!isAdvanced && userTurnContent !== null) {
      this.messages = [...cleanedHistory, { role: 'user', content: userTurnContent }];
      this.input = '';
    }

    const result = await this.execution.run(built.value, this.streamEnabled);
    if (!isAdvanced && result.ok && result.assistantText) {
      this.messages = [...this.messages, { role: 'assistant', content: result.assistantText }];
    }
  };

  constructor() {
    $effect(() => {
      void this.model;
      void this.surface;
      void this.activeOperation;
      this.streamCapability.disable();
    });

    $effect(() => {
      if (
        this.activeOperation !== 'generation' &&
        this.activeOperation !== 'token_count' &&
        this.surface !== 'openai'
      ) {
        this.surface = 'openai';
      }
    });

    $effect(() => {
      if (this.viewMode === 'compare' && this.routes.data?.length) {
        this.compare.seedRoutes(this.routes.data.map((route) => route.slug));
      }
    });

    onDestroy(() => {
      this.streamCapability.cancel();
      this.execution.cancelStream();
      this.compare.cancelAll();
    });
  }
}
