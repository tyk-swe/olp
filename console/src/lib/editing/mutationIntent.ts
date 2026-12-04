import { snapshotNativeJSON, stringifyNativeJSON } from '#lib/nativeJson.js';

export class MutationIntent {
  private pending?: { intent: unknown; input: unknown; requestId: string };

  prepare<T>(input: T): { input: T; requestId: string };
  prepare<T, I>(intent: I, build: () => T): { input: T; requestId: string };
  prepare<T, I>(intent: I, build?: () => T) {
    if (
      !this.pending ||
      stringifyNativeJSON(this.pending.intent) !== stringifyNativeJSON(intent)
    ) {
      const captured = snapshotNativeJSON(intent);
      this.pending = {
        intent: captured,
        input: build ? snapshotNativeJSON(build()) : captured,
        requestId: crypto.randomUUID()
      };
    }
    return {
      input: this.pending.input as T,
      requestId: this.pending.requestId
    };
  }

  reset() {
    this.pending = undefined;
  }

  get unresolved() {
    return this.pending !== undefined;
  }

  async submit<I, R>(
    input: I,
    send: (input: I, requestId: string) => Promise<R>
  ): Promise<R> {
    const submission = this.prepare(input);
    return this.complete(submission.requestId, () =>
      send(submission.input, submission.requestId)
    );
  }

  async submitBuilt<I, B, R>(
    input: I,
    build: () => B,
    send: (input: B, requestId: string) => Promise<R>
  ): Promise<R> {
    const submission = this.prepare(input, build);
    return this.complete(submission.requestId, () =>
      send(submission.input, submission.requestId)
    );
  }

  private async complete<R>(
    requestId: string,
    send: () => Promise<R>
  ): Promise<R> {
    const result = await send();
    if (this.pending?.requestId === requestId) this.reset();
    return result;
  }
}

export class MutationIntents {
  private pending = new Map<string, MutationIntent>();

  async submit<I, R>(
    key: string,
    input: I,
    send: (input: I, requestId: string) => Promise<R>
  ): Promise<R> {
    const intent = this.pending.get(key) ?? new MutationIntent();
    this.pending.set(key, intent);
    const result = await intent.submit(input, send);
    if (this.pending.get(key) === intent && !intent.unresolved)
      this.pending.delete(key);
    return result;
  }

  reset() {
    for (const intent of this.pending.values()) intent.reset();
    this.pending.clear();
  }
}
