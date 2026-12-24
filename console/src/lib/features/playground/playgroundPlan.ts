import { inspectionDialects } from '#lib/features/routes/routing/inspectionDialects.js';
import { SIMULATION_DIALECTS } from '#lib/management/enums.js';
import type { PlaygroundOperation } from '#lib/requestTemplates.js';
import type { InspectRoutingInput } from './api';
import { nativeDialects, publicNativeOperations, type NativeOperation } from './nativeOperation';

export type Mode = 'text' | 'tools' | 'structured';
export type Composer = 'basic' | 'advanced';
export type PlaygroundSurface = 'openai' | 'anthropic' | 'gemini';

type SimulationDialect = NonNullable<InspectRoutingInput['dialect']>;

type PlaygroundPlanInput = {
  composer: Composer;
  operation: PlaygroundOperation;
  surface: PlaygroundSurface;
  strict: boolean;
  template: string;
  nativeDialect: string;
  inspectDialect: string;
  stream: boolean;
  operationKnown: boolean;
  route?: string;
  apiKey?: string;
  hasAudioFile?: boolean;
};

type PlaygroundClient =
  | { kind: 'composer'; advanced: boolean }
  | { kind: 'native'; operation: NativeOperation; dialect: string }
  | { kind: 'strict' }
  | { kind: 'audio' }
  | { kind: 'realtime' };

export type PlaygroundPlan = PlaygroundClient & {
  activeOperation: PlaygroundOperation;
  submissionError: string | null;
  inspection: {
    surface: InspectRoutingInput['surface'];
    mode: InspectRoutingInput['mode'];
    dialect: SimulationDialect | undefined;
    registeredNative: boolean;
    clientContract: string | undefined;
    dialects: readonly string[];
  };
};

function toSimulationDialect(value: string | undefined): SimulationDialect | undefined {
  return SIMULATION_DIALECTS.find((candidate) => candidate === value);
}

function nativeOperationFor(operation: PlaygroundOperation): NativeOperation | null {
  switch (operation) {
    case 'decision':
    case 'embeddings':
    case 'rerank':
    case 'moderation':
    case 'classification':
    case 'scoring':
    case 'token_count':
    case 'ocr':
    case 'search':
      return operation;
    case 'generation':
    case 'translation':
    case 'realtime':
      return null;
  }
}

function resolveInspectionSurface(
  operation: PlaygroundOperation,
  surface: PlaygroundSurface,
  nativeDialect: string,
  registeredNative: boolean
): InspectRoutingInput['surface'] {
  if (!registeredNative) return surface;
  if (!publicNativeOperations.has(operation)) return 'native';
  return (
    (['openai', 'gemini'] as const).find((candidate) =>
      inspectionDialects(operation, candidate).includes(nativeDialect)
    ) ?? 'native'
  );
}

function resolveInspectionMode(
  operation: PlaygroundOperation,
  registeredNative: boolean,
  stream: boolean
): InspectRoutingInput['mode'] {
  if (operation === 'realtime') return 'realtime';
  if (registeredNative) return 'unary';
  return stream ? 'streaming' : 'unary';
}

const nativeOnlyOperations: ReadonlySet<string> = new Set([...publicNativeOperations, 'classification', 'scoring']);

function resolveClient(
  input: PlaygroundPlanInput,
  operation: PlaygroundOperation,
  nativeDialect: string,
  hasNativeDialects: boolean
): PlaygroundClient {
  if (operation === 'realtime') return { kind: 'realtime' };
  if (operation === 'translation') return { kind: 'audio' };
  const advanced = input.composer === 'advanced';
  if (!input.strict && !nativeOnlyOperations.has(operation)) return { kind: 'composer', advanced };
  if (operation === 'generation') {
    if (advanced && input.surface === 'openai' && input.template === 'legacy-completions')
      return { kind: 'native', operation: 'completions', dialect: 'openai-completions' };
    return { kind: 'strict' };
  }
  const nativeOp = nativeOperationFor(operation);
  if (hasNativeDialects && nativeOp) return { kind: 'native', operation: nativeOp, dialect: nativeDialect };
  return { kind: 'composer', advanced };
}

function resolveSubmissionError(
  input: PlaygroundPlanInput,
  operation: PlaygroundOperation,
  client: PlaygroundClient
): string | null {
  if (input.composer === 'advanced' && !input.operationKnown)
    return `The route does not offer the ${operation} operation.`;
  if (client.kind === 'realtime') {
    return 'Use the Realtime trace tab to inspect captured events locally.';
  }
  if (client.kind === 'composer') return null;
  if (input.route !== undefined && !input.route.trim()) return 'Enter an active route slug.';
  if (client.kind === 'native' && !client.dialect) return 'Choose a registered native dialect for this operation.';
  if (!input.apiKey?.trim()) return 'Enter an inference API key for this route.';
  if (client.kind === 'audio' && !input.hasAudioFile) return 'Choose an audio file to translate.';
  return null;
}

export function resolvePlaygroundPlan(input: PlaygroundPlanInput): PlaygroundPlan {
  const advanced = input.composer === 'advanced';
  const operation = advanced ? input.operation : 'generation';
  const options = nativeDialects(operation);
  const nativeDialect = options.includes(input.nativeDialect) ? input.nativeDialect : (options[0] ?? '');
  const registeredNative = advanced && (input.strict || nativeOnlyOperations.has(operation)) && options.length > 0;
  const inspectOptions = inspectionDialects(operation, input.surface);
  const selectedDialect = registeredNative
    ? nativeDialect
    : advanced && inspectOptions.includes(input.inspectDialect)
      ? input.inspectDialect
      : undefined;
  const client = resolveClient(input, operation, nativeDialect, options.length > 0);
  return {
    ...client,
    activeOperation: operation,
    submissionError: resolveSubmissionError(input, operation, client),
    inspection: {
      surface: resolveInspectionSurface(operation, input.surface, nativeDialect, registeredNative),
      mode: resolveInspectionMode(operation, registeredNative, input.stream),
      dialect: toSimulationDialect(selectedDialect),
      registeredNative,
      clientContract: registeredNative && operation === 'embeddings' ? 'raw-vector-storage/1' : undefined,
      dialects: registeredNative ? options : inspectOptions
    }
  };
}
