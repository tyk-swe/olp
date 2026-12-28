import { useQueryClient, type QueryClient } from '@tanstack/svelte-query';
import { abortError, errorMessage } from '#lib/management/http.js';
import type { PlaygroundMessage, PlaygroundRequest } from './api';
import { PlaygroundExecution } from './playgroundExecution.svelte';
import type { PlaygroundSurface } from './playgroundPlan';
import { cloneMessage, type PersistedCompareSnapshot } from './playgroundStorage';
import { parseMaxOutputTokens, parseTemperature, parseTopP } from './validation';

export const MAX_COMPARE_LANES = 3;

export type CompareSharedSettings = {
  surface: PlaygroundSurface;
  systemPrompt: string;
  temperature: string;
  topP: string;
  maxOutputTokens: string;
  stream: boolean;
  validateVariables?: () => string | null;
  renderText?: (text: string) => string;
  renderMessages?: (messages: readonly PlaygroundMessage[]) => PlaygroundMessage[];
};

export class CompareLane {
  readonly id: string;
  model = $state('');
  messages = $state<PlaygroundMessage[]>([]);
  showRawFrames = $state(false);
  laneError = $state<string | null>(null);
  failedPrompt = $state<string | null>(null);
  readonly execution: PlaygroundExecution;
  private laneEpoch = 0;

  constructor(id: string, model: string, capturePrincipal: () => () => boolean, queryClient: QueryClient) {
    this.id = id;
    this.model = model;
    this.execution = new PlaygroundExecution(capturePrincipal, queryClient);
  }

  get running(): boolean {
    return this.execution.streaming || this.execution.mutation.isPending;
  }

  get error(): string | null {
    if (this.laneError) return this.laneError;
    if (this.execution.streamProblem) return this.execution.streamProblem;
    if (this.execution.lastError) return this.execution.lastError;
    if (this.execution.mutation.isError && !abortError(this.execution.mutation.error)) {
      return errorMessage(this.execution.mutation.error, 'The playground request failed.');
    }
    return null;
  }

  private get unaryData() {
    return this.execution.lastResponse ?? this.execution.mutation.data;
  }

  get providerModel(): string | null {
    return this.execution.streamDone?.provider_model ?? this.unaryData?.provider_model ?? null;
  }

  get finishReason(): string | null {
    return this.execution.streamDone?.finish_reason ?? this.unaryData?.finish_reason ?? null;
  }

  get ttftMs(): number | null {
    const val = this.execution.streamDone?.ttft_ms ?? this.unaryData?.ttft_ms;
    return typeof val === 'number' ? val : null;
  }

  get latencyMs(): number | null {
    const val = this.execution.streamDone?.latency_ms ?? this.unaryData?.latency_ms;
    return typeof val === 'number' ? val : null;
  }

  get usage() {
    return this.execution.streamDone?.usage ?? this.unaryData?.usage ?? null;
  }

  get estimatedCost(): string | null {
    const val = this.execution.streamDone?.estimated_cost ?? this.unaryData?.estimated_cost;
    return typeof val === 'string' ? val : null;
  }

  get currency(): string | null {
    return this.execution.streamDone?.currency ?? this.unaryData?.currency ?? null;
  }

  get hasMetrics(): boolean {
    return Boolean(this.execution.streamDone || this.unaryData);
  }

  beginRun(): number {
    this.laneEpoch += 1;
    this.laneError = null;
    this.failedPrompt = null;
    return this.laneEpoch;
  }

  isCurrentRun(epoch: number): boolean {
    return this.laneEpoch === epoch;
  }

  cancel = () => {
    this.execution.cancel();
  };

  clear = () => {
    this.laneEpoch += 1;
    this.execution.clear();
    this.messages = [];
    this.laneError = null;
    this.failedPrompt = null;
  };

  resetForPrincipalChange = () => {
    this.laneEpoch += 1;
    this.execution.resetForPrincipalChange();
    this.messages = [];
    this.laneError = null;
    this.failedPrompt = null;
  };
}

export class CompareState {
  private readonly pool: CompareLane[];
  private activeIds = $state<string[]>([]);
  private submitEpoch = 0;
  followUpInput = $state('');
  settingsCollapsed = $state(false);
  validationError = $state('');
  streamEnabled = $state(true);

  constructor(
    private readonly readShared: () => CompareSharedSettings,
    private readonly capturePrincipal: () => () => boolean
  ) {
    const queryClient = useQueryClient();
    this.pool = Array.from(
      { length: MAX_COMPARE_LANES },
      (_, index) => new CompareLane(`lane-${index + 1}`, '', this.capturePrincipal, queryClient)
    );
    this.activeIds = [this.pool[0]!.id, this.pool[1]!.id];
  }

  get lanes(): CompareLane[] {
    return this.activeIds
      .map((id) => this.pool.find((lane) => lane.id === id))
      .filter((lane): lane is CompareLane => lane !== undefined);
  }

  get running(): boolean {
    return this.lanes.some((lane) => lane.running);
  }

  get canAddLane(): boolean {
    return this.activeIds.length < MAX_COMPARE_LANES;
  }

  get bestTtft(): number | null {
    const values = this.lanes.map((l) => l.ttftMs).filter((v): v is number => v !== null);
    return values.length >= 2 ? Math.min(...values) : null;
  }

  get bestLatency(): number | null {
    const values = this.lanes.map((l) => l.latencyMs).filter((v): v is number => v !== null);
    return values.length >= 2 ? Math.min(...values) : null;
  }

  get bestCost(): number | null {
    const priced = this.lanes.filter(
      (lane) => lane.estimatedCost?.trim() && Number.isFinite(Number(lane.estimatedCost))
    );
    const currency = priced[0]?.currency;
    if (priced.length < 2 || !currency || priced.some((lane) => lane.currency !== currency)) return null;
    return Math.min(...priced.map((lane) => Number(lane.estimatedCost)));
  }

  seedRoutes(slugs: string[]) {
    if (slugs.length === 0) return;
    const allEmpty = this.lanes.every((l) => !l.model.trim());
    if (!allEmpty) return;
    const desired = Math.min(MAX_COMPARE_LANES, Math.max(2, slugs.length));
    this.activeIds = this.pool.slice(0, desired).map((lane) => lane.id);
    this.lanes.forEach((lane, i) => {
      lane.model = slugs[i] ?? '';
    });
  }

  addLane = (model = '') => {
    if (!this.canAddLane) return;
    const next = this.pool.find((lane) => !this.activeIds.includes(lane.id));
    if (!next) return;
    next.clear();
    next.model = model;
    this.activeIds = [...this.activeIds, next.id];
  };

  removeLane = (id: string) => {
    if (this.activeIds.length <= 1) return;
    const target = this.pool.find((l) => l.id === id);
    target?.clear();
    if (target) target.model = '';
    this.activeIds = this.activeIds.filter((activeId) => activeId !== id);
  };

  clearAll = () => {
    this.submitEpoch += 1;
    this.validationError = '';
    this.followUpInput = '';
    for (const lane of this.lanes) {
      lane.clear();
    }
  };

  cancelAll = () => {
    for (const lane of this.lanes) {
      lane.cancel();
    }
  };

  resetForPrincipalChange = () => {
    this.submitEpoch += 1;
    this.validationError = '';
    this.followUpInput = '';
    for (const lane of this.lanes) {
      lane.resetForPrincipalChange();
    }
  };

  resetToBlank = () => {
    this.submitEpoch += 1;
    this.validationError = '';
    this.followUpInput = '';
    this.streamEnabled = true;
    this.settingsCollapsed = false;
    for (const lane of this.pool) {
      lane.clear();
      lane.model = '';
      lane.showRawFrames = false;
    }
    this.activeIds = [this.pool[0]!.id, this.pool[1]!.id];
  };

  exportSnapshot(): PersistedCompareSnapshot {
    return {
      lanes: this.lanes.map((lane) => ({
        id: lane.id,
        model: lane.model,
        messages: lane.messages.map(cloneMessage),
        showRawFrames: lane.showRawFrames
      })),
      followUpInput: this.followUpInput,
      streamEnabled: this.streamEnabled,
      settingsCollapsed: this.settingsCollapsed
    };
  }

  restoreSnapshot(snapshot: PersistedCompareSnapshot): void {
    this.submitEpoch += 1;
    this.validationError = '';
    this.followUpInput = snapshot.followUpInput ?? '';
    this.streamEnabled = Boolean(snapshot.streamEnabled);
    this.settingsCollapsed = Boolean(snapshot.settingsCollapsed);

    for (const lane of this.pool) {
      lane.clear();
      lane.model = '';
      lane.showRawFrames = false;
    }

    const incoming = snapshot.lanes.slice(0, MAX_COMPARE_LANES);
    if (incoming.length === 0) {
      this.activeIds = [this.pool[0]!.id, this.pool[1]!.id];
      return;
    }

    const nextIds: string[] = [];
    for (let i = 0; i < incoming.length; i += 1) {
      const saved = incoming[i]!;
      const target =
        this.pool.find((lane) => lane.id === saved.id && !nextIds.includes(lane.id)) ??
        this.pool.find((lane) => !nextIds.includes(lane.id));
      if (!target) break;
      target.model = saved.model ?? '';
      target.messages = (saved.messages ?? []).map(cloneMessage);
      target.showRawFrames = Boolean(saved.showRawFrames);
      nextIds.push(target.id);
    }

    this.activeIds = nextIds.length > 0 ? nextIds : [this.pool[0]!.id, this.pool[1]!.id];
  }

  private parseSharedParams() {
    const shared = this.readShared();
    const variableError = shared.validateVariables?.();
    if (variableError) {
      this.validationError = variableError;
      return null;
    }
    const temperature = parseTemperature(shared.temperature);
    if (!temperature.ok) {
      this.validationError = temperature.error;
      return null;
    }
    const topP = parseTopP(shared.topP);
    if (!topP.ok) {
      this.validationError = topP.error;
      return null;
    }
    const maxOutputTokens = parseMaxOutputTokens(shared.maxOutputTokens);
    if (!maxOutputTokens.ok) {
      this.validationError = maxOutputTokens.error;
      return null;
    }
    const renderedSystem = shared.renderText ? shared.renderText(shared.systemPrompt) : shared.systemPrompt;
    const system = renderedSystem.trim() ? renderedSystem.trim() : undefined;
    return { shared, system, temperature: temperature.value, topP: topP.value, maxOutputTokens: maxOutputTokens.value };
  }

  private async runLanePrompt(
    lane: CompareLane,
    prompt: string,
    params: NonNullable<ReturnType<CompareState['parseSharedParams']>>
  ): Promise<'ok' | 'failed' | 'canceled' | 'cleared'> {
    const epoch = lane.beginRun();
    const previousMessages = [...lane.messages];
    const nextMessages: PlaygroundMessage[] = [...previousMessages, { role: 'user', content: prompt }];
    lane.messages = nextMessages;
    const renderedMessages = params.shared.renderMessages ? params.shared.renderMessages(nextMessages) : nextMessages;
    const req: PlaygroundRequest = {
      model: lane.model.trim(),
      surface: params.shared.surface,
      messages: renderedMessages,
      ...(params.system !== undefined ? { system: params.system } : {}),
      ...(params.temperature !== undefined ? { temperature: params.temperature } : {}),
      ...(params.topP !== undefined ? { top_p: params.topP } : {}),
      ...(params.maxOutputTokens !== undefined ? { max_output_tokens: params.maxOutputTokens } : {}),
      ...(params.shared.stream ? { stream: true } : {})
    };
    const result = await lane.execution.run(req, params.shared.stream);
    if (!lane.isCurrentRun(epoch)) {
      return 'cleared';
    }
    if (result.ok) {
      if (result.assistantText) {
        lane.messages = [...lane.messages, { role: 'assistant', content: result.assistantText }];
      }
      lane.failedPrompt = null;
      return 'ok';
    }
    lane.messages = previousMessages;
    if (result.canceled) {
      lane.failedPrompt = null;
      return 'canceled';
    }
    lane.failedPrompt = prompt;
    return 'failed';
  }

  retryLane = async (id: string) => {
    const lane = this.lanes.find((item) => item.id === id);
    if (!lane || lane.running || !lane.failedPrompt) return;
    if (!lane.model.trim()) {
      lane.laneError = 'Select a route slug to retry.';
      return;
    }
    this.validationError = '';
    const params = this.parseSharedParams();
    if (!params) return;
    await this.runLanePrompt(lane, lane.failedPrompt, params);
  };

  submit = async (event?: SubmitEvent) => {
    event?.preventDefault();
    this.validationError = '';
    const prompt = this.followUpInput.trim();
    if (!prompt) {
      this.validationError = 'Enter a message to send to the comparison routes.';
      return;
    }
    const activeLanes = this.lanes.filter((lane) => lane.model.trim() !== '');
    if (activeLanes.length === 0) {
      this.validationError = 'Select at least one route slug to compare.';
      return;
    }

    const params = this.parseSharedParams();
    if (!params) return;

    const epoch = ++this.submitEpoch;
    this.followUpInput = '';

    const outcomes = await Promise.all(activeLanes.map((lane) => this.runLanePrompt(lane, prompt, params)));
    if (
      epoch === this.submitEpoch &&
      outcomes.every((outcome) => outcome === 'failed' || outcome === 'canceled') &&
      !this.followUpInput
    ) {
      this.followUpInput = prompt;
    }
  };
}
