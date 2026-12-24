import { createMutation, type QueryClient } from '@tanstack/svelte-query';
import { readResult } from '#lib/editing/result.js';
import { abortError, errorMessage } from '#lib/management/http.js';
import {
  runPlayground,
  streamPlayground,
  type PlaygroundRequest,
  type PlaygroundResponse,
  type PlaygroundStreamDone
} from './api';
import { extractStreamText } from './streamText';

export type PlaygroundRunResult = {
  ok: boolean;
  assistantText: string;
  response?: PlaygroundResponse;
  streamDone?: PlaygroundStreamDone | null;
};

export class PlaygroundExecution {
  readonly mutation;
  streaming = $state(false);
  streamText = $state('');
  streamAssistantText = $state('');
  streamDone = $state<PlaygroundStreamDone | null>(null);
  streamProblem = $state<string | null>(null);
  lastResponse = $state<PlaygroundResponse | null>(null);
  lastError = $state<string | null>(null);
  completedRequest = $state<PlaygroundRequest | null>(null);
  private streamAbort: AbortController | null = null;

  constructor(
    private readonly capturePrincipal: () => () => boolean,
    queryClient?: QueryClient
  ) {
    this.mutation = createMutation(() => ({ mutationFn: runPlayground }), queryClient ? () => queryClient : undefined);
  }

  get hasStream() {
    return Boolean(
      this.streaming || this.streamText || this.streamAssistantText || this.streamDone || this.streamProblem
    );
  }

  get hasOutput() {
    return Boolean(
      this.streamText ||
      this.streamAssistantText ||
      this.streamDone ||
      this.streamProblem ||
      this.lastResponse ||
      this.mutation.data
    );
  }

  cancelStream = () => {
    this.streamAbort?.abort();
  };

  resetOutput = () => {
    this.streamText = '';
    this.streamAssistantText = '';
    this.streamDone = null;
    this.streamProblem = null;
    this.lastResponse = null;
    this.lastError = null;
    this.mutation.reset();
  };

  clear = () => {
    this.streamAbort?.abort();
    this.resetOutput();
    this.completedRequest = null;
  };

  resetForPrincipalChange = () => {
    this.streamAbort?.abort();
    this.streamAbort = null;
    this.streaming = false;
    this.resetOutput();
    this.completedRequest = null;
  };

  async run(request: PlaygroundRequest, stream: boolean): Promise<PlaygroundRunResult> {
    this.resetOutput();
    this.completedRequest = request;
    if (stream) {
      return this.runStream(request);
    }
    const isCurrent = this.capturePrincipal();
    const res = await readResult(() => this.mutation.mutateAsync(request));
    if (!isCurrent()) return { ok: false, assistantText: '' };
    if (!res.ok) {
      this.lastError = errorMessage(res.error, 'The playground request failed.');
      return { ok: false, assistantText: '' };
    }
    this.lastResponse = res.value;
    return { ok: true, assistantText: res.value.output_text ?? '', response: res.value };
  }

  private async runStream(request: PlaygroundRequest): Promise<PlaygroundRunResult> {
    const isCurrent = this.capturePrincipal();
    const abort = new AbortController();
    this.streamAbort = abort;
    this.streaming = true;
    let terminal = false;
    let failed = false;
    const result = await readResult(() =>
      streamPlayground(
        request,
        {
          frame: (frame) => {
            if (!isCurrent()) return;
            this.streamText += frame;
            const delta = extractStreamText(frame);
            if (delta) this.streamAssistantText += delta;
          },
          done: (meta) => {
            if (!isCurrent()) return;
            terminal = true;
            this.streamDone = meta;
          },
          error: (problem) => {
            if (!isCurrent()) return;
            terminal = true;
            failed = true;
            this.streamProblem = problem.message ?? 'The playground stream failed.';
          }
        },
        abort.signal
      )
    );
    if (this.streamAbort === abort) this.streamAbort = null;
    if (!isCurrent()) return { ok: false, assistantText: '' };
    if (!result.ok) {
      failed = true;
      if (!abortError(result.error)) {
        this.streamProblem = errorMessage(result.error, 'The playground stream failed.');
      }
    } else if (!terminal && !abort.signal.aborted) {
      failed = true;
      this.streamProblem = 'The stream ended before completion.';
    }
    this.streaming = false;
    return {
      ok: !failed && !abort.signal.aborted,
      assistantText: this.streamAssistantText,
      streamDone: this.streamDone
    };
  }
}
