import { createMutation, type QueryClient } from '@tanstack/svelte-query';
import { readResult } from '#lib/editing/result.js';
import { abortError, errorMessage } from '#lib/management/http.js';
import type { NativeObject } from '#lib/nativeJson.js';
import { markFirstRequestVerified } from '#lib/features/overview/setupVerification.svelte.js';
import {
  runPlayground,
  streamPlayground,
  type PlaygroundRequest,
  type PlaygroundResponse,
  type PlaygroundStreamDone,
  type PlaygroundToolExecution
} from './api';
import { translateAudio, type TranslationFormat } from './audioTranslation';
import {
  nextTurn,
  recoverTurn,
  streamTurn,
  submissionID,
  unaryTurn,
  type ReadyTurn,
  type ToolCall
} from './browserContinuation';
import { runNativeOperation, type NativeOperation, type NativeOperationResult } from './nativeOperation';
import { extractStreamText } from './streamText';

export type PlaygroundRunResult = {
  ok: boolean;
  canceled?: boolean;
  assistantText: string;
  response?: PlaygroundResponse;
  streamDone?: PlaygroundStreamDone | null;
};

export type PublicMode = 'native' | 'audio' | 'strict';
export type PublicBusy = 'native' | 'audio' | 'strict-first' | 'strict-next' | 'strict-recover';

export type NativeRunResult = {
  operation: NativeOperation;
  dialect: string;
  route: string;
  result: NativeOperationResult;
};

export type AudioRunResult = { route: string; format: TranslationFormat; text: string };

export type StrictPending = { submission: string; request: ReadyTurn['request']; route: string };

export class PlaygroundExecution {
  readonly mutation;
  streaming = $state(false);
  streamText = $state('');
  streamAssistantText = $state('');
  streamToolExecutions = $state<PlaygroundToolExecution[]>([]);
  streamDone = $state<PlaygroundStreamDone | null>(null);
  streamProblem = $state<string | null>(null);
  lastResponse = $state<PlaygroundResponse | null>(null);
  lastError = $state<string | null>(null);
  completedRequest = $state<PlaygroundRequest | null>(null);

  publicMode = $state<PublicMode | null>(null);
  publicBusy = $state<PublicBusy | null>(null);
  publicError = $state<string | null>(null);
  publicLatencyMs = $state<number | null>(null);
  nativeResult = $state<NativeRunResult | null>(null);
  audioResult = $state<AudioRunResult | null>(null);
  strictTurns = $state<ReadyTurn[]>([]);
  strictActiveIndex = $state(0);
  strictToolResults = $state<string[]>([]);
  strictPending = $state<StrictPending | null>(null);
  strictRoute = $state('');

  private runAbort: AbortController | null = null;
  private runEpoch = 0;
  private streamAbort: AbortController | null = null;
  private publicAbort: AbortController | null = null;
  private publicEpoch = 0;

  constructor(
    private readonly capturePrincipal: () => () => boolean,
    queryClient?: QueryClient
  ) {
    this.mutation = createMutation(
      () => ({
        mutationFn: ({ request, signal }: { request: PlaygroundRequest; signal: AbortSignal }) =>
          runPlayground(request, signal)
      }),
      queryClient ? () => queryClient : undefined
    );
  }

  get hasStream() {
    return Boolean(
      this.streaming ||
      this.streamText ||
      this.streamAssistantText ||
      this.streamToolExecutions.length ||
      this.streamDone ||
      this.streamProblem
    );
  }

  get running() {
    return this.mutation.isPending || this.streaming || this.publicBusy !== null;
  }

  get canCancel() {
    return this.running;
  }

  get hasOutput() {
    return Boolean(
      this.streamText ||
      this.streamAssistantText ||
      this.streamToolExecutions.length ||
      this.streamDone ||
      this.streamProblem ||
      this.lastResponse ||
      this.mutation.data ||
      this.nativeResult ||
      this.audioResult ||
      this.strictTurns.length ||
      this.strictPending ||
      this.publicError
    );
  }

  get strictActiveTurn(): ReadyTurn | null {
    return this.strictTurns[this.strictActiveIndex] ?? null;
  }

  get strictToolCalls(): ToolCall[] {
    return this.strictActiveTurn?.assistant.tool_calls ?? [];
  }

  cancelStream = () => {
    this.streamAbort?.abort();
  };

  cancel = () => {
    if (this.runAbort) {
      this.runAbort.abort();
      this.runAbort = null;
      this.mutation.reset();
    }
    this.streamAbort?.abort();
    this.publicAbort?.abort();
  };

  private abortActiveRun() {
    this.runEpoch += 1;
    this.runAbort?.abort();
    this.runAbort = null;
    this.streamAbort?.abort();
    this.streamAbort = null;
    this.streaming = false;
  }

  private resetPublicOutput() {
    this.publicEpoch += 1;
    this.publicAbort?.abort();
    this.publicAbort = null;
    this.publicMode = null;
    this.publicBusy = null;
    this.publicError = null;
    this.publicLatencyMs = null;
    this.nativeResult = null;
    this.audioResult = null;
    this.strictTurns = [];
    this.strictActiveIndex = 0;
    this.strictToolResults = [];
    this.strictPending = null;
    this.strictRoute = '';
  }

  resetOutput = () => {
    this.abortActiveRun();
    this.streamText = '';
    this.streamAssistantText = '';
    this.streamToolExecutions = [];
    this.streamDone = null;
    this.streamProblem = null;
    this.lastResponse = null;
    this.lastError = null;
    this.mutation.reset();
    this.resetPublicOutput();
  };

  clear = () => {
    this.resetOutput();
    this.completedRequest = null;
  };

  resetForPrincipalChange = () => {
    this.resetOutput();
    this.completedRequest = null;
  };

  async run(request: PlaygroundRequest, stream: boolean): Promise<PlaygroundRunResult> {
    this.resetOutput();
    const owner = this.runEpoch;
    this.completedRequest = request;
    if (stream) {
      return this.runStream(request, owner);
    }
    const isCurrent = this.capturePrincipal();
    const abort = new AbortController();
    this.runAbort = abort;
    const res = await readResult(() => this.mutation.mutateAsync({ request, signal: abort.signal }));
    if (this.runAbort === abort) this.runAbort = null;
    if (owner !== this.runEpoch || !isCurrent()) {
      return { ok: false, canceled: true, assistantText: '' };
    }
    if (!res.ok) {
      if (abortError(res.error) || abort.signal.aborted) {
        this.mutation.reset();
        return { ok: false, canceled: true, assistantText: '' };
      }
      this.lastError = errorMessage(res.error, 'The playground request failed.');
      return { ok: false, canceled: false, assistantText: '' };
    }
    if (abort.signal.aborted) {
      this.mutation.reset();
      return { ok: false, canceled: true, assistantText: '' };
    }
    this.lastResponse = res.value;
    markFirstRequestVerified();
    return { ok: true, canceled: false, assistantText: res.value.output_text ?? '', response: res.value };
  }

  async runNative(operation: NativeOperation, dialect: string, route: string, key: string, requestText: string) {
    this.resetOutput();
    this.completedRequest = null;
    this.publicMode = 'native';
    await this.runPublicAction(
      'native',
      'The public native operation could not be completed.',
      (signal) => runNativeOperation(operation, dialect, route, key, requestText, signal),
      (result) => {
        this.nativeResult = { operation, dialect, route, result };
      }
    );
  }

  async runAudio(
    route: string,
    key: string,
    file: File,
    prompt: string,
    temperature: string,
    format: TranslationFormat
  ) {
    this.resetOutput();
    this.completedRequest = null;
    this.publicMode = 'audio';
    await this.runPublicAction(
      'audio',
      'Audio translation failed.',
      (signal) => translateAudio(route, key, file, prompt, temperature, format, signal),
      (text) => {
        this.audioResult = { route, format, text };
      }
    );
  }

  async runStrictFirst(route: string, key: string, request: NativeObject) {
    this.resetOutput();
    this.completedRequest = null;
    this.publicMode = 'strict';
    this.strictRoute = route;
    const submission = submissionID();
    this.strictPending = { submission, request, route };
    await this.runPublicAction(
      'strict-first',
      'The public inference request could not be completed.',
      (signal) => streamTurn(key, request, submission, signal),
      (turn) => this.addStrictTurn(turn)
    );
  }

  async continueStrict(key: string) {
    const active = this.strictActiveTurn;
    const calls = this.strictToolCalls;
    if (this.publicBusy !== null || !active || !calls.length) return;
    const built = nextTurn(
      active,
      calls.map((call, index) => ({ tool_call_id: call.id, content: this.strictToolResults[index] ?? '' }))
    );
    if (!built.ok) {
      this.publicError = built.error;
      return;
    }
    const submission = submissionID();
    this.strictPending = { submission, request: built.value, route: this.strictRoute };
    await this.runPublicAction(
      'strict-next',
      'The public inference request could not be completed.',
      (signal) => unaryTurn(key, built.value, submission, active.handle, signal),
      (turn) => this.addStrictTurn(turn)
    );
  }

  async recoverStrict(key: string) {
    const pendingTurn = this.strictPending;
    if (this.publicBusy !== null || !pendingTurn) return;
    await this.runPublicAction(
      'strict-recover',
      'The public inference request could not be completed.',
      (signal) => recoverTurn(key, pendingTurn.submission, pendingTurn.request, signal),
      (turn) => this.addStrictTurn(turn)
    );
  }

  selectStrictTurn = (index: number) => {
    this.strictActiveIndex = index;
    this.strictToolResults = this.strictTurns[index]?.assistant.tool_calls?.map(() => '') ?? [];
    this.publicError = null;
  };

  private addStrictTurn(turn: ReadyTurn) {
    this.strictTurns = [...this.strictTurns, turn];
    this.strictActiveIndex = this.strictTurns.length - 1;
    this.strictToolResults = turn.assistant.tool_calls?.map(() => '') ?? [];
    this.strictPending = null;
  }

  private async runPublicAction<T>(
    busyKind: PublicBusy,
    fallback: string,
    send: (signal: AbortSignal) => Promise<T>,
    accept: (value: T) => void
  ) {
    if (this.publicBusy !== null) return;
    const owner = this.publicEpoch;
    const isCurrent = this.capturePrincipal();
    const abort = new AbortController();
    this.publicAbort = abort;
    this.publicBusy = busyKind;
    this.publicError = null;
    const started = performance.now();
    const result = await readResult(() => send(abort.signal));
    if (this.publicAbort === abort) this.publicAbort = null;
    if (owner !== this.publicEpoch || !isCurrent()) return;
    this.publicBusy = null;
    if (abort.signal.aborted) return;
    if (!result.ok) {
      if (!abortError(result.error)) {
        this.publicError = errorMessage(result.error, fallback);
      }
      return;
    }
    this.publicLatencyMs = Math.max(0, Math.round(performance.now() - started));
    accept(result.value);
  }

  private async runStream(request: PlaygroundRequest, owner: number): Promise<PlaygroundRunResult> {
    const isCurrent = this.capturePrincipal();
    const abort = new AbortController();
    this.streamAbort = abort;
    this.streaming = true;
    const canReceive = () => !abort.signal.aborted && owner === this.runEpoch && isCurrent();
    let terminal = false;
    let failed = false;
    const result = await readResult(() =>
      streamPlayground(
        request,
        {
          frame: (frame) => {
            if (!canReceive()) return;
            this.streamText += frame;
            const delta = extractStreamText(frame);
            if (delta) this.streamAssistantText += delta;
          },
          toolCall: (execution) => {
            if (!canReceive()) return;
            const idx = this.streamToolExecutions.findIndex(
              (item) => item.turn === execution.turn && item.tool_call_id === execution.tool_call_id
            );
            if (idx >= 0) {
              this.streamToolExecutions = this.streamToolExecutions.map((item, i) => (i === idx ? execution : item));
            } else {
              this.streamToolExecutions = [...this.streamToolExecutions, execution];
            }
          },
          toolResult: (execution) => {
            if (!canReceive()) return;
            const idx = this.streamToolExecutions.findIndex(
              (item) => item.turn === execution.turn && item.tool_call_id === execution.tool_call_id
            );
            if (idx >= 0) {
              this.streamToolExecutions = this.streamToolExecutions.map((item, i) => (i === idx ? execution : item));
            } else {
              this.streamToolExecutions = [...this.streamToolExecutions, execution];
            }
          },
          done: (meta) => {
            if (!canReceive()) return;
            terminal = true;
            this.streamDone = meta;
            if (meta.tool_executions?.length) {
              this.streamToolExecutions = meta.tool_executions;
            }
            markFirstRequestVerified();
          },
          error: (problem) => {
            if (!canReceive()) return;
            terminal = true;
            failed = true;
            this.streamProblem = problem.message ?? 'The playground stream failed.';
          }
        },
        abort.signal
      )
    );
    if (this.streamAbort === abort) this.streamAbort = null;
    if (owner !== this.runEpoch || !isCurrent()) {
      return { ok: false, canceled: true, assistantText: '' };
    }
    const canceled = abort.signal.aborted || (!result.ok && abortError(result.error));
    if (!result.ok) {
      failed = true;
      if (!canceled) {
        this.streamProblem = errorMessage(result.error, 'The playground stream failed.');
      }
    } else if (!terminal && !canceled) {
      failed = true;
      this.streamProblem = 'The stream ended before completion.';
    }
    this.streaming = false;
    return { ok: !failed && !canceled, canceled, assistantText: this.streamAssistantText, streamDone: this.streamDone };
  }
}
