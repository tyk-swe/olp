import { useQueryClient, type QueryClient } from '@tanstack/svelte-query';
import { errorMessage } from '#lib/management/http.js';
import type { PlaygroundMessage, PlaygroundRequest } from './api';
import { PlaygroundExecution } from './playgroundExecution.svelte';
import type { PlaygroundSurface } from './playgroundPlan';
import { parseMaxOutputTokens, parseTemperature, parseTopP } from './validation';

export const MAX_COMPARE_LANES = 3;

export type CompareSharedSettings = {
  surface: PlaygroundSurface;
  systemPrompt: string;
  temperature: string;
  topP: string;
  maxOutputTokens: string;
  stream: boolean;
};

export class CompareLane {
  readonly id: string;
  model = $state('');
  messages = $state<PlaygroundMessage[]>([]);
  showRawFrames = $state(false);
  laneError = $state<string | null>(null);
  readonly execution: PlaygroundExecution;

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
    if (this.execution.mutation.isError) {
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

  cancel = () => {
    this.execution.cancelStream();
  };

  clear = () => {
    this.execution.clear();
    this.messages = [];
    this.laneError = null;
  };

  resetForPrincipalChange = () => {
    this.execution.resetForPrincipalChange();
    this.messages = [];
    this.laneError = null;
  };
}

export class CompareState {
  private readonly pool: CompareLane[];
  private activeIds = $state<string[]>([]);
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
    const values = this.lanes
      .map((l) => (l.estimatedCost !== null ? Number(l.estimatedCost) : NaN))
      .filter((v) => Number.isFinite(v));
    return values.length >= 2 ? Math.min(...values) : null;
  }

  seedRoutes(slugs: string[]) {
    if (slugs.length === 0) return;
    const allEmpty = this.lanes.every((l) => !l.model.trim());
    if (!allEmpty) return;
    const desired = Math.min(MAX_COMPARE_LANES, Math.max(2, slugs.length));
    this.activeIds = this.pool.slice(0, desired).map((lane) => lane.id);
    this.lanes.forEach((lane, i) => {
      lane.model = slugs[i] ?? slugs[0] ?? '';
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
    this.validationError = '';
    this.followUpInput = '';
    for (const lane of this.lanes) {
      lane.resetForPrincipalChange();
    }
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

    const shared = this.readShared();
    const temperature = parseTemperature(shared.temperature);
    if (!temperature.ok) {
      this.validationError = temperature.error;
      return;
    }
    const topP = parseTopP(shared.topP);
    if (!topP.ok) {
      this.validationError = topP.error;
      return;
    }
    const maxOutputTokens = parseMaxOutputTokens(shared.maxOutputTokens);
    if (!maxOutputTokens.ok) {
      this.validationError = maxOutputTokens.error;
      return;
    }

    const system = shared.systemPrompt.trim() ? shared.systemPrompt.trim() : undefined;
    this.followUpInput = '';

    await Promise.allSettled(
      activeLanes.map(async (lane) => {
        lane.laneError = null;
        const nextMessages: PlaygroundMessage[] = [...lane.messages, { role: 'user', content: prompt }];
        lane.messages = nextMessages;
        const req: PlaygroundRequest = {
          model: lane.model.trim(),
          surface: shared.surface,
          messages: nextMessages,
          ...(system !== undefined ? { system } : {}),
          ...(temperature.value !== undefined ? { temperature: temperature.value } : {}),
          ...(topP.value !== undefined ? { top_p: topP.value } : {}),
          ...(maxOutputTokens.value !== undefined ? { max_output_tokens: maxOutputTokens.value } : {}),
          ...(shared.stream ? { stream: true } : {})
        };
        const result = await lane.execution.run(req, shared.stream);
        if (result.ok && result.assistantText) {
          lane.messages = [...lane.messages, { role: 'assistant', content: result.assistantText }];
        }
      })
    );
  };
}
