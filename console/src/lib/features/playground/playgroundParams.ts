import { playgroundTemplates, type PlaygroundOperation } from '#lib/requestTemplates.js';
import type { Composer, PlaygroundSurface } from './playgroundPlan';

export const PLAYGROUND_COMPOSER_OPERATIONS: readonly PlaygroundOperation[] = [
  'generation',
  'decision',
  'ocr',
  'search',
  'token_count',
  'embeddings',
  'moderation',
  'rerank',
  'classification',
  'scoring',
  'translation'
];

const COMPOSER_OPERATION_SET: ReadonlySet<string> = new Set(PLAYGROUND_COMPOSER_OPERATIONS);

export type PlaygroundInitialParams = {
  route?: string | null;
  surface?: string | null;
  operation?: string | null;
  prompt?: string | null;
  revision?: string | null;
  replayRequestId?: string | null;
};

export type ResolvedPlaygroundInitialParams = {
  route: string;
  composer: Composer;
  operation: PlaygroundOperation;
  surface: PlaygroundSurface;
  templateKey: string | null;
  prompt?: string;
  revision?: string;
  replayRequestId?: string;
};

export function normalizePlaygroundSurface(raw?: string | null): PlaygroundSurface | null {
  const value = raw?.trim().toLowerCase() ?? '';
  if (!value) return null;
  if (value === 'openai' || value === 'openai-chat' || value === 'openai-responses') return 'openai';
  if (value === 'anthropic' || value === 'anthropic-messages') return 'anthropic';
  if (value === 'gemini' || value === 'gemini-generate-content') return 'gemini';
  return null;
}

export function normalizePlaygroundOperation(raw?: string | null): PlaygroundOperation | null {
  const value = raw?.trim().toLowerCase() ?? '';
  if (!value) return null;
  if (value === 'chat.completions' || value === 'chat_completions' || value === 'completions') {
    return 'generation';
  }
  if (COMPOSER_OPERATION_SET.has(value)) {
    return value as PlaygroundOperation;
  }
  return null;
}

export function surfaceAllowedForOperation(operation: PlaygroundOperation, surface: PlaygroundSurface): boolean {
  if (operation === 'generation' || operation === 'token_count') return true;
  return surface === 'openai';
}

function findTemplateForOperation(operation: PlaygroundOperation, surface: PlaygroundSurface): string | null {
  const exactSurface = playgroundTemplates.find(
    (template) => template.operation === operation && template.surface === surface
  );
  if (exactSurface) return exactSurface.key;
  const generic = playgroundTemplates.find((template) => template.operation === operation && !template.nativeDialect);
  if (generic) return generic.key;
  const anyForOperation = playgroundTemplates.find((template) => template.operation === operation);
  return anyForOperation?.key ?? null;
}

export function hasExplicitPlaygroundParams(params: PlaygroundInitialParams): boolean {
  return Boolean(
    params.route?.trim() ||
    params.surface?.trim() ||
    params.operation?.trim() ||
    params.prompt?.trim() ||
    params.revision?.trim() ||
    params.replayRequestId?.trim()
  );
}

export function resolvePlaygroundInitialParams(params: PlaygroundInitialParams): ResolvedPlaygroundInitialParams {
  const route = params.route?.trim() ?? '';
  const operation = normalizePlaygroundOperation(params.operation) ?? 'generation';
  const composer: Composer = operation === 'generation' ? 'basic' : 'advanced';
  const requestedSurface = normalizePlaygroundSurface(params.surface) ?? 'openai';
  const surface: PlaygroundSurface = surfaceAllowedForOperation(operation, requestedSurface)
    ? requestedSurface
    : 'openai';
  const templateKey = composer === 'advanced' ? findTemplateForOperation(operation, surface) : null;
  const prompt = params.prompt?.trim() ?? '';
  const revision = prompt ? (params.revision?.trim() ?? '') : '';
  const replayRequestId = params.replayRequestId?.trim() ?? '';

  return {
    route,
    composer,
    operation,
    surface,
    templateKey,
    ...(prompt ? { prompt } : {}),
    ...(revision ? { revision } : {}),
    ...(replayRequestId ? { replayRequestId } : {})
  };
}

export function buildPlaygroundReplayHref(baseHref: string, input: PlaygroundInitialParams): string {
  const params = new URLSearchParams();
  const route = input.route?.trim() ?? '';
  const rawSurface = input.surface?.trim() ?? '';
  const rawOperation = input.operation?.trim() ?? '';
  const prompt = input.prompt?.trim() ?? '';
  const revision = prompt ? (input.revision?.trim() ?? '') : '';
  const replayRequestId = input.replayRequestId?.trim() ?? '';

  if (route) params.set('route', route);
  if (rawSurface) {
    params.set('surface', normalizePlaygroundSurface(rawSurface) ?? rawSurface);
  }
  if (rawOperation) {
    params.set('operation', normalizePlaygroundOperation(rawOperation) ?? rawOperation);
  }
  if (prompt) params.set('prompt', prompt);
  if (revision) params.set('revision', revision);
  if (replayRequestId) params.set('replay_request_id', replayRequestId);

  const query = params.toString();
  return query ? `${baseHref}?${query}` : baseHref;
}
