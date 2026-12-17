import { createMutation } from '@tanstack/svelte-query';
import { readResult } from '#lib/editing/result.js';
import { abortError, errorMessage } from '#lib/management/http.js';
import { runPlayground, streamPlayground, type PlaygroundRequest, type PlaygroundStreamDone } from './api';

export class PlaygroundExecution {
  readonly mutation = createMutation(() => ({ mutationFn: runPlayground }));
  streaming = $state(false);
  streamText = $state('');
  streamDone = $state<PlaygroundStreamDone | null>(null);
  streamProblem = $state<string | null>(null);
  completedRequest = $state<PlaygroundRequest | null>(null);
  private streamAbort: AbortController | null = null;

  constructor(private readonly capturePrincipal: () => () => boolean) {}

  get hasStream() {
    return Boolean(this.streaming || this.streamText || this.streamDone || this.streamProblem);
  }

  get hasOutput() {
    return Boolean(this.streamText || this.streamDone || this.streamProblem || this.mutation.data);
  }

  cancelStream = () => {
    this.streamAbort?.abort();
  };

  resetOutput = () => {
    this.streamText = '';
    this.streamDone = null;
    this.streamProblem = null;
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

  async run(request: PlaygroundRequest, stream: boolean) {
    this.resetOutput();
    this.completedRequest = request;
    if (stream) {
      await this.runStream(request);
      return;
    }
    const isCurrent = this.capturePrincipal();
    await readResult(() => this.mutation.mutateAsync(request));
    if (!isCurrent()) return;
  }

  private async runStream(request: PlaygroundRequest) {
    const isCurrent = this.capturePrincipal();
    const abort = new AbortController();
    this.streamAbort = abort;
    this.streaming = true;
    let terminal = false;
    const result = await readResult(() =>
      streamPlayground(
        request,
        {
          frame: (frame) => {
            if (!isCurrent()) return;
            this.streamText += frame;
          },
          done: (meta) => {
            if (!isCurrent()) return;
            terminal = true;
            this.streamDone = meta;
          },
          error: (problem) => {
            if (!isCurrent()) return;
            terminal = true;
            this.streamProblem = problem.message ?? 'The playground stream failed.';
          }
        },
        abort.signal
      )
    );
    if (this.streamAbort === abort) this.streamAbort = null;
    if (!isCurrent()) return;
    if (!result.ok) {
      if (!abortError(result.error)) {
        this.streamProblem = errorMessage(result.error, 'The playground stream failed.');
      }
    } else if (!terminal && !abort.signal.aborted) {
      this.streamProblem = 'The stream ended before completion.';
    }
    this.streaming = false;
  }
}
