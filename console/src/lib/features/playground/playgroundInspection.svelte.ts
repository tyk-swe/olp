import { createMutation, createQuery } from '@tanstack/svelte-query';
import { apiKeyQueries } from '#lib/domain/api-keys/queries.js';
import { readResult } from '#lib/editing/result.js';
import { errorMessage } from '#lib/management/http.js';
import type { PlaygroundOperation } from '#lib/requestTemplates.js';
import { inspectRouting, type InspectRoutingInput, type PlaygroundStreamDone } from './api';
import type { Composer, PlaygroundPlan, PlaygroundSurface } from './playgroundPlan';
import { buildInspectionInput } from './validation';

export type InspectionSnapshot = {
  composer: Composer;
  model: string;
  surface: PlaygroundSurface;
  operation: PlaygroundOperation;
  activeOperation: PlaygroundOperation;
  rawJson: string;
  routing: string;
  stream: boolean;
  inspectDialect: string;
  nativeDialect: string;
  plan: PlaygroundPlan;
};

export class PlaygroundInspection {
  open = $state(false);
  keyId = $state('');
  seed = $state('');
  error = $state('');
  private inspectedInputs = $state('');
  readonly apiKeys = createQuery(() => ({ ...apiKeyQueries.all(), enabled: this.open }));
  readonly simulation = createMutation(() => ({ mutationFn: (input: InspectRoutingInput) => inspectRouting(input) }));

  constructor(
    private readonly readSnapshot: () => InspectionSnapshot,
    private readonly capturePrincipal: () => () => boolean
  ) {}

  private fingerprint(snapshot: InspectionSnapshot) {
    return JSON.stringify([
      snapshot.model,
      snapshot.surface,
      snapshot.operation,
      snapshot.composer,
      snapshot.rawJson,
      snapshot.stream,
      snapshot.routing,
      this.keyId,
      this.seed,
      snapshot.inspectDialect,
      snapshot.nativeDialect
    ]);
  }

  reset = () => {
    this.simulation.reset();
    this.error = '';
    this.inspectedInputs = '';
  };

  clearRun = () => {
    this.simulation.reset();
    this.error = '';
  };

  explanationFor(streamRouting: PlaygroundStreamDone['routing'], responseRouting: PlaygroundStreamDone['routing']) {
    if (this.simulation.data?.length && this.inspectedInputs === this.fingerprint(this.readSnapshot())) {
      return { dryRun: true, decisions: this.simulation.data };
    }
    if (streamRouting?.length) {
      return { dryRun: false, decisions: streamRouting };
    }
    if (responseRouting?.length) {
      return { dryRun: false, decisions: responseRouting };
    }
    return null;
  }

  explain = async () => {
    this.error = '';
    const snapshot = this.readSnapshot();
    if (!snapshot.model.trim()) {
      this.error = 'Enter an active route slug.';
      return;
    }
    const version = this.fingerprint(snapshot);
    const input = buildInspectionInput({
      composer: snapshot.composer,
      model: snapshot.model,
      operation: snapshot.activeOperation,
      rawJson: snapshot.rawJson,
      routing: snapshot.routing,
      stream: snapshot.stream,
      simulateKeyId: this.keyId,
      simulateSeed: this.seed,
      plan: snapshot.plan
    });
    if (!input.ok) {
      this.error = input.error;
      return;
    }
    const isCurrent = this.capturePrincipal();
    const result = await readResult(() => this.simulation.mutateAsync(input.value));
    if (!isCurrent()) return;
    if (!result.ok) {
      this.error = errorMessage(result.error, 'The routing explanation could not be produced.');
      return;
    }
    this.inspectedInputs = version;
  };
}
