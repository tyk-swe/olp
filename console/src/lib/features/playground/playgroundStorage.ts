import type { PlaygroundOperation } from '#lib/requestTemplates.js';
import type { PlaygroundImageAttachment, PlaygroundMessage, PlaygroundToolExecutionMode } from './api';
import type { TranslationFormat } from './audioTranslation';
import { estimateJsonBytes, isDataImageUrl } from './imageAttachments';
import type { Composer, Mode, PlaygroundSurface } from './playgroundPlan';
import type { PlaygroundToolSource, ResponseFormatMode, ToolChoiceSelection } from './validation';

export const PLAYGROUND_STORAGE_VERSION = 'v1';
export const MAX_PLAYGROUND_SESSIONS = 100;
export const MAX_SESSION_STORAGE_BYTES = 256 * 1024;
export const MAX_INLINE_IMAGE_BYTES = 64 * 1024;
export const MAX_TOTAL_STORAGE_BYTES = 3 * 1024 * 1024;

export type BrowserStorageLike = Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>;

export type PersistedCompareLane = { id: string; model: string; messages: PlaygroundMessage[]; showRawFrames: boolean };

export type PersistedCompareSnapshot = {
  lanes: PersistedCompareLane[];
  followUpInput: string;
  streamEnabled: boolean;
  settingsCollapsed: boolean;
};

export type PlaygroundSessionSnapshot = {
  viewMode: 'single' | 'compare';
  composer: Composer;
  mode: Mode;
  operation: PlaygroundOperation;
  surface: PlaygroundSurface;
  model: string;
  input: string;
  inputAttachments: PlaygroundImageAttachment[];
  systemPrompt: string;
  messages: PlaygroundMessage[];
  rawJson: string;
  templateKey: string;
  nativeDialect: string;
  inspectDialect: string;
  temperature: string;
  topP: string;
  maxOutputTokens: string;
  routing: string;
  toolsJson: string;
  toolChoice: ToolChoiceSelection;
  responseFormat: ResponseFormatMode;
  toolSource: PlaygroundToolSource;
  selectedMcpServerIds: string[];
  selectedToolsetIds: string[];
  toolExecutionMode: PlaygroundToolExecutionMode;
  maxIterations: string;
  maxToolCalls: string;
  schemaJson: string;
  audioPrompt: string;
  audioTemperature: string;
  audioFormat: TranslationFormat;
  compare: PersistedCompareSnapshot;
};

export type PlaygroundSavedSession = {
  id: string;
  title: string;
  customTitle: boolean;
  pinned: boolean;
  viewMode: 'single' | 'compare';
  createdAt: number;
  updatedAt: number;
  snapshot: PlaygroundSessionSnapshot;
  omittedImagesCount?: number;
};

export type PlaygroundPresetParams = {
  surface: PlaygroundSurface;
  mode: Mode;
  temperature: string;
  topP: string;
  maxOutputTokens: string;
  routing: string;
  responseFormat: ResponseFormatMode;
  schemaJson: string;
  toolsJson: string;
  toolChoice: ToolChoiceSelection;
  toolSource: PlaygroundToolSource;
  selectedMcpServerIds: string[];
  selectedToolsetIds: string[];
  toolExecutionMode: PlaygroundToolExecutionMode;
  maxIterations: string;
  maxToolCalls: string;
};

export type PlaygroundParameterPreset = {
  id: string;
  name: string;
  createdAt: number;
  updatedAt: number;
  params: PlaygroundPresetParams;
};

export type PlaygroundStorageScope = { userId: string; origin?: string };

export type StorageWriteResult = { ok: boolean; omittedImagesCount: number; evictedCount: number; notice: string };

const MAX_TITLE_LENGTH = 60;

export function resolveStorageOrigin(explicitOrigin?: string): string {
  const trimmed = explicitOrigin?.trim();
  if (trimmed) return trimmed;
  try {
    const origin = globalThis.location?.origin;
    if (origin && origin !== 'null') return origin;
  } catch {
    // ignore location access errors in non-browser runtimes
  }
  return 'default';
}

export function playgroundStorageKeys(scope: PlaygroundStorageScope): {
  sessions: string;
  activeSession: string;
  presets: string;
} {
  const origin = encodeURIComponent(resolveStorageOrigin(scope.origin));
  const user = encodeURIComponent(scope.userId.trim());
  const prefix = `olp:playground:${PLAYGROUND_STORAGE_VERSION}:${origin}:${user}`;
  return { sessions: `${prefix}:sessions`, activeSession: `${prefix}:active-session`, presets: `${prefix}:presets` };
}

export function generateStorageId(prefix: string): string {
  try {
    if (typeof globalThis.crypto?.randomUUID === 'function') {
      return `${prefix}-${globalThis.crypto.randomUUID()}`;
    }
  } catch {
    // fallback below
  }
  const random = Math.random().toString(36).slice(2, 10);
  return `${prefix}-${Date.now().toString(36)}-${random}`;
}

function normalizeTitleText(raw: string): string {
  const collapsed = raw.replace(/\s+/g, ' ').trim();
  if (!collapsed) return '';
  if (collapsed.length <= MAX_TITLE_LENGTH) return collapsed;
  return `${collapsed.slice(0, MAX_TITLE_LENGTH - 1).trimEnd()}…`;
}

export function deriveSessionTitle(snapshot: PlaygroundSessionSnapshot): string {
  if (snapshot.viewMode === 'compare') {
    for (const lane of snapshot.compare.lanes) {
      const firstUser = lane.messages.find((msg) => msg.role === 'user' && msg.content.trim() !== '');
      if (firstUser) return normalizeTitleText(firstUser.content);
    }
    if (snapshot.compare.followUpInput.trim()) {
      return normalizeTitleText(snapshot.compare.followUpInput);
    }
  } else {
    const firstUser = snapshot.messages.find((msg) => msg.role === 'user' && msg.content.trim() !== '');
    if (firstUser) return normalizeTitleText(firstUser.content);
    if (snapshot.input.trim()) {
      return normalizeTitleText(snapshot.input);
    }
  }

  if (snapshot.systemPrompt.trim()) {
    return normalizeTitleText(snapshot.systemPrompt);
  }

  if (snapshot.viewMode === 'compare') {
    const models = snapshot.compare.lanes.map((lane) => lane.model.trim()).filter(Boolean);
    if (models.length > 0) {
      return normalizeTitleText(`Compare: ${models.join(' vs ')}`);
    }
    return 'Untitled compare session';
  }

  if (snapshot.model.trim()) {
    return normalizeTitleText(snapshot.model);
  }

  return 'Untitled session';
}

export function sessionRouteSummary(snapshot: PlaygroundSessionSnapshot): string {
  if (snapshot.viewMode === 'compare') {
    const models = snapshot.compare.lanes.map((lane) => lane.model.trim()).filter(Boolean);
    return models.length > 0 ? models.join(', ') : 'No routes selected';
  }
  return snapshot.model.trim() || 'No route selected';
}

export function cloneMessage(msg: PlaygroundMessage): PlaygroundMessage {
  return {
    role: msg.role,
    content: msg.content,
    ...(msg.tool_call_id !== undefined ? { tool_call_id: msg.tool_call_id } : {}),
    ...(msg.tool_calls?.length ? { tool_calls: msg.tool_calls.map((call) => ({ ...call })) } : {}),
    ...(msg.attachments?.length ? { attachments: msg.attachments.map((att) => ({ ...att })) } : {})
  };
}

function stripDataImagesFromAttachments(
  attachments: readonly PlaygroundImageAttachment[] | undefined,
  predicate: (att: PlaygroundImageAttachment) => boolean
): { kept: PlaygroundImageAttachment[]; omitted: number } {
  if (!attachments?.length) return { kept: [], omitted: 0 };
  const kept: PlaygroundImageAttachment[] = [];
  let omitted = 0;
  for (const att of attachments) {
    if (isDataImageUrl(att.url) && predicate(att)) {
      omitted += 1;
    } else {
      kept.push({ ...att });
    }
  }
  return { kept, omitted };
}

function stripDataImagesFromSnapshot(
  snapshot: PlaygroundSessionSnapshot,
  predicate: (att: PlaygroundImageAttachment) => boolean
): { snapshot: PlaygroundSessionSnapshot; omitted: number } {
  let omitted = 0;
  const inputRes = stripDataImagesFromAttachments(snapshot.inputAttachments, predicate);
  omitted += inputRes.omitted;

  const messages = snapshot.messages.map((msg) => {
    if (!msg.attachments?.length) return cloneMessage(msg);
    const res = stripDataImagesFromAttachments(msg.attachments, predicate);
    omitted += res.omitted;
    const cloned = cloneMessage(msg);
    if (res.kept.length > 0) {
      cloned.attachments = res.kept;
    } else {
      delete cloned.attachments;
    }
    return cloned;
  });

  const lanes = snapshot.compare.lanes.map((lane) => ({
    ...lane,
    messages: lane.messages.map((msg) => {
      if (!msg.attachments?.length) return cloneMessage(msg);
      const res = stripDataImagesFromAttachments(msg.attachments, predicate);
      omitted += res.omitted;
      const cloned = cloneMessage(msg);
      if (res.kept.length > 0) {
        cloned.attachments = res.kept;
      } else {
        delete cloned.attachments;
      }
      return cloned;
    })
  }));

  return {
    snapshot: { ...snapshot, inputAttachments: inputRes.kept, messages, compare: { ...snapshot.compare, lanes } },
    omitted
  };
}

export function sanitizeSessionSnapshotForStorage(
  rawSnapshot: PlaygroundSessionSnapshot,
  maxSessionBytes = MAX_SESSION_STORAGE_BYTES
): { snapshot: PlaygroundSessionSnapshot; omittedImagesCount: number } {
  // Explicitly construct snapshot without any non-persistable fields (e.g. publicApiKey, audioFiles).
  const base: PlaygroundSessionSnapshot = {
    viewMode: rawSnapshot.viewMode === 'compare' ? 'compare' : 'single',
    composer: rawSnapshot.composer === 'advanced' ? 'advanced' : 'basic',
    mode: rawSnapshot.mode,
    operation: rawSnapshot.operation,
    surface: rawSnapshot.surface,
    model: rawSnapshot.model,
    input: rawSnapshot.input,
    inputAttachments: rawSnapshot.inputAttachments.map((att) => ({ ...att })),
    systemPrompt: rawSnapshot.systemPrompt,
    messages: rawSnapshot.messages.map(cloneMessage),
    rawJson: rawSnapshot.rawJson,
    templateKey: rawSnapshot.templateKey,
    nativeDialect: rawSnapshot.nativeDialect,
    inspectDialect: rawSnapshot.inspectDialect,
    temperature: rawSnapshot.temperature,
    topP: rawSnapshot.topP,
    maxOutputTokens: rawSnapshot.maxOutputTokens,
    routing: rawSnapshot.routing,
    toolsJson: rawSnapshot.toolsJson,
    toolChoice: rawSnapshot.toolChoice,
    responseFormat: rawSnapshot.responseFormat,
    toolSource: rawSnapshot.toolSource,
    selectedMcpServerIds: [...rawSnapshot.selectedMcpServerIds],
    selectedToolsetIds: [...rawSnapshot.selectedToolsetIds],
    toolExecutionMode: rawSnapshot.toolExecutionMode,
    maxIterations: rawSnapshot.maxIterations,
    maxToolCalls: rawSnapshot.maxToolCalls,
    schemaJson: rawSnapshot.schemaJson,
    audioPrompt: rawSnapshot.audioPrompt,
    audioTemperature: rawSnapshot.audioTemperature,
    audioFormat: rawSnapshot.audioFormat,
    compare: {
      lanes: rawSnapshot.compare.lanes
        .slice(0, 3)
        .map((lane) => ({
          id: lane.id,
          model: lane.model,
          messages: lane.messages.map(cloneMessage),
          showRawFrames: Boolean(lane.showRawFrames)
        })),
      followUpInput: rawSnapshot.compare.followUpInput,
      streamEnabled: Boolean(rawSnapshot.compare.streamEnabled),
      settingsCollapsed: Boolean(rawSnapshot.compare.settingsCollapsed)
    }
  };

  let omittedImagesCount = 0;
  let current = base;

  // First pass: omit individual oversized inline base64 images.
  const firstPass = stripDataImagesFromSnapshot(current, (att) => estimateJsonBytes(att) > MAX_INLINE_IMAGE_BYTES);
  current = firstPass.snapshot;
  omittedImagesCount += firstPass.omitted;

  // Second pass: if session still exceeds per-session budget, omit all inline base64 images.
  if (estimateJsonBytes(current) > maxSessionBytes) {
    const secondPass = stripDataImagesFromSnapshot(current, () => true);
    current = secondPass.snapshot;
    omittedImagesCount += secondPass.omitted;
  }

  return { snapshot: current, omittedImagesCount };
}

export function enforceSessionLimit(
  sessions: readonly PlaygroundSavedSession[],
  maxSessions = MAX_PLAYGROUND_SESSIONS
): { sessions: PlaygroundSavedSession[]; evictedCount: number } {
  const sorted = [...sessions].sort((a, b) => b.updatedAt - a.updatedAt);
  if (sorted.length <= maxSessions) {
    return { sessions: sorted, evictedCount: 0 };
  }

  let evictedCount = 0;
  const working = [...sorted];
  while (working.length > maxSessions) {
    // Find oldest non-pinned session (from the tail since sorted descending by updatedAt).
    let evictIndex = -1;
    for (let i = working.length - 1; i >= 0; i -= 1) {
      if (!working[i]!.pinned) {
        evictIndex = i;
        break;
      }
    }
    if (evictIndex === -1) {
      // All remaining sessions are pinned; evict oldest overall to strictly respect the cap.
      evictIndex = working.length - 1;
    }
    working.splice(evictIndex, 1);
    evictedCount += 1;
  }

  return { sessions: working, evictedCount };
}

function isObjectRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function parseSavedSessions(raw: string | null): PlaygroundSavedSession[] {
  if (!raw) return [];
  try {
    const parsed: unknown = JSON.parse(raw);
    if (!Array.isArray(parsed)) return [];
    const valid: PlaygroundSavedSession[] = [];
    for (const item of parsed) {
      if (!isObjectRecord(item)) continue;
      if (typeof item.id !== 'string' || !item.id.trim()) continue;
      if (typeof item.title !== 'string') continue;
      if (!isObjectRecord(item.snapshot)) continue;
      const snapshot = item.snapshot as unknown as PlaygroundSessionSnapshot;
      if (!isObjectRecord(snapshot.compare) || !Array.isArray(snapshot.compare.lanes)) continue;
      const sanitized = sanitizeSessionSnapshotForStorage(snapshot).snapshot;
      valid.push({
        id: item.id,
        title: item.title,
        customTitle: Boolean(item.customTitle),
        pinned: Boolean(item.pinned),
        viewMode: sanitized.viewMode,
        createdAt: typeof item.createdAt === 'number' && Number.isFinite(item.createdAt) ? item.createdAt : Date.now(),
        updatedAt: typeof item.updatedAt === 'number' && Number.isFinite(item.updatedAt) ? item.updatedAt : Date.now(),
        snapshot: sanitized,
        ...(typeof item.omittedImagesCount === 'number' && item.omittedImagesCount > 0
          ? { omittedImagesCount: item.omittedImagesCount }
          : {})
      });
    }
    return valid.sort((a, b) => b.updatedAt - a.updatedAt);
  } catch {
    return [];
  }
}

function parsePresets(raw: string | null): PlaygroundParameterPreset[] {
  if (!raw) return [];
  try {
    const parsed: unknown = JSON.parse(raw);
    if (!Array.isArray(parsed)) return [];
    const valid: PlaygroundParameterPreset[] = [];
    for (const item of parsed) {
      if (!isObjectRecord(item)) continue;
      if (typeof item.id !== 'string' || !item.id.trim()) continue;
      if (typeof item.name !== 'string' || !item.name.trim()) continue;
      if (!isObjectRecord(item.params)) continue;
      const params = item.params as unknown as PlaygroundPresetParams;
      valid.push({
        id: item.id,
        name: item.name.trim(),
        createdAt: typeof item.createdAt === 'number' && Number.isFinite(item.createdAt) ? item.createdAt : Date.now(),
        updatedAt: typeof item.updatedAt === 'number' && Number.isFinite(item.updatedAt) ? item.updatedAt : Date.now(),
        params: {
          surface: params.surface === 'anthropic' || params.surface === 'gemini' ? params.surface : 'openai',
          mode: params.mode === 'tools' || params.mode === 'structured' ? params.mode : 'text',
          temperature: typeof params.temperature === 'string' ? params.temperature : '',
          topP: typeof params.topP === 'string' ? params.topP : '',
          maxOutputTokens: typeof params.maxOutputTokens === 'string' ? params.maxOutputTokens : '',
          routing: typeof params.routing === 'string' ? params.routing : '{}',
          responseFormat:
            params.responseFormat === 'text' || params.responseFormat === 'json_object'
              ? params.responseFormat
              : 'json_schema',
          schemaJson: typeof params.schemaJson === 'string' ? params.schemaJson : '',
          toolsJson: typeof params.toolsJson === 'string' ? params.toolsJson : '',
          toolChoice: typeof params.toolChoice === 'string' ? (params.toolChoice as ToolChoiceSelection) : 'auto',
          toolSource:
            params.toolSource === 'mcp_servers' || params.toolSource === 'toolsets' ? params.toolSource : 'inline',
          selectedMcpServerIds: Array.isArray(params.selectedMcpServerIds)
            ? params.selectedMcpServerIds.filter((id): id is string => typeof id === 'string')
            : [],
          selectedToolsetIds: Array.isArray(params.selectedToolsetIds)
            ? params.selectedToolsetIds.filter((id): id is string => typeof id === 'string')
            : [],
          toolExecutionMode: params.toolExecutionMode === 'live' ? 'live' : 'validate',
          maxIterations: typeof params.maxIterations === 'string' ? params.maxIterations : '5',
          maxToolCalls: typeof params.maxToolCalls === 'string' ? params.maxToolCalls : '16'
        }
      });
    }
    return valid.sort((a, b) => b.updatedAt - a.updatedAt);
  } catch {
    return [];
  }
}

export function loadSavedSessions(
  storage: BrowserStorageLike | undefined,
  scope: PlaygroundStorageScope
): PlaygroundSavedSession[] {
  if (!storage || !scope.userId.trim()) return [];
  try {
    const keys = playgroundStorageKeys(scope);
    return parseSavedSessions(storage.getItem(keys.sessions));
  } catch {
    return [];
  }
}

export function loadActiveSessionId(
  storage: BrowserStorageLike | undefined,
  scope: PlaygroundStorageScope
): string | null {
  if (!storage || !scope.userId.trim()) return null;
  try {
    const keys = playgroundStorageKeys(scope);
    const value = storage.getItem(keys.activeSession)?.trim() ?? '';
    return value || null;
  } catch {
    return null;
  }
}

export function saveActiveSessionId(
  storage: BrowserStorageLike | undefined,
  scope: PlaygroundStorageScope,
  sessionId: string | null
): void {
  if (!storage || !scope.userId.trim()) return;
  try {
    const keys = playgroundStorageKeys(scope);
    if (!sessionId) {
      storage.removeItem(keys.activeSession);
    } else {
      storage.setItem(keys.activeSession, sessionId);
    }
  } catch {
    // ignore storage errors on active session pointer
  }
}

export function saveSessionsList(
  storage: BrowserStorageLike | undefined,
  scope: PlaygroundStorageScope,
  sessions: readonly PlaygroundSavedSession[],
  options: { maxSessions?: number; maxTotalBytes?: number; maxSessionBytes?: number } = {}
): StorageWriteResult {
  if (!storage || !scope.userId.trim()) {
    return { ok: false, omittedImagesCount: 0, evictedCount: 0, notice: '' };
  }

  const maxSessions = options.maxSessions ?? MAX_PLAYGROUND_SESSIONS;
  const maxTotalBytes = options.maxTotalBytes ?? MAX_TOTAL_STORAGE_BYTES;
  const maxSessionBytes = options.maxSessionBytes ?? MAX_SESSION_STORAGE_BYTES;

  let omittedImagesCount = 0;
  let working: PlaygroundSavedSession[] = sessions.map((session) => {
    const sanitized = sanitizeSessionSnapshotForStorage(session.snapshot, maxSessionBytes);
    omittedImagesCount += sanitized.omittedImagesCount;
    return {
      ...session,
      viewMode: sanitized.snapshot.viewMode,
      snapshot: sanitized.snapshot,
      ...(sanitized.omittedImagesCount > 0 ? { omittedImagesCount: sanitized.omittedImagesCount } : {})
    };
  });

  const limited = enforceSessionLimit(working, maxSessions);
  working = limited.sessions;
  let evictedCount = limited.evictedCount;

  // Enforce total storage byte budget before attempting write.
  if (estimateJsonBytes(working) > maxTotalBytes) {
    // First strip remaining inline data images from oldest sessions to newest.
    for (let i = working.length - 1; i >= 0 && estimateJsonBytes(working) > maxTotalBytes; i -= 1) {
      const stripped = stripDataImagesFromSnapshot(working[i]!.snapshot, () => true);
      if (stripped.omitted > 0) {
        omittedImagesCount += stripped.omitted;
        working[i] = {
          ...working[i]!,
          snapshot: stripped.snapshot,
          omittedImagesCount: (working[i]!.omittedImagesCount ?? 0) + stripped.omitted
        };
      }
    }
    // Next evict oldest non-pinned sessions until within total budget (keep at least 1 session).
    while (working.length > 1 && estimateJsonBytes(working) > maxTotalBytes) {
      let evictIndex = -1;
      for (let i = working.length - 1; i >= 0; i -= 1) {
        if (!working[i]!.pinned) {
          evictIndex = i;
          break;
        }
      }
      if (evictIndex === -1) evictIndex = working.length - 1;
      working.splice(evictIndex, 1);
      evictedCount += 1;
    }
  }

  const keys = playgroundStorageKeys(scope);
  const tryWrite = (list: PlaygroundSavedSession[]): boolean => {
    try {
      storage.setItem(keys.sessions, JSON.stringify(list));
      return true;
    } catch {
      return false;
    }
  };

  if (tryWrite(working)) {
    const notice = buildStorageNotice(omittedImagesCount, evictedCount, false);
    return { ok: true, omittedImagesCount, evictedCount, notice };
  }

  // QuotaExceededError fallback: strip all inline images, then evict oldest sessions until write succeeds.
  for (let i = 0; i < working.length; i += 1) {
    const stripped = stripDataImagesFromSnapshot(working[i]!.snapshot, () => true);
    if (stripped.omitted > 0) {
      omittedImagesCount += stripped.omitted;
      working[i] = {
        ...working[i]!,
        snapshot: stripped.snapshot,
        omittedImagesCount: (working[i]!.omittedImagesCount ?? 0) + stripped.omitted
      };
    }
  }
  if (tryWrite(working)) {
    const notice = buildStorageNotice(omittedImagesCount, evictedCount, false);
    return { ok: true, omittedImagesCount, evictedCount, notice };
  }

  while (working.length > 1) {
    let evictIndex = -1;
    for (let i = working.length - 1; i >= 0; i -= 1) {
      if (!working[i]!.pinned) {
        evictIndex = i;
        break;
      }
    }
    if (evictIndex === -1) evictIndex = working.length - 1;
    working.splice(evictIndex, 1);
    evictedCount += 1;
    if (tryWrite(working)) {
      const notice = buildStorageNotice(omittedImagesCount, evictedCount, false);
      return { ok: true, omittedImagesCount, evictedCount, notice };
    }
  }

  return {
    ok: false,
    omittedImagesCount,
    evictedCount,
    notice:
      'Browser storage is full. Local Playground history could not be saved; clear older sessions or browser site data.'
  };
}

function buildStorageNotice(omittedImagesCount: number, evictedCount: number, failed: boolean): string {
  if (failed) {
    return 'Browser storage is full. Local Playground history could not be saved.';
  }
  const parts: string[] = [];
  if (omittedImagesCount > 0) {
    parts.push(
      omittedImagesCount === 1
        ? 'An oversized inline image was omitted from local browser history to stay within storage limits.'
        : `${omittedImagesCount} oversized inline images were omitted from local browser history to stay within storage limits.`
    );
  }
  if (evictedCount > 0 && omittedImagesCount === 0) {
    // Normal 100-session cap eviction does not need a warning banner unless images were also stripped.
    return '';
  }
  return parts.join(' ');
}

export function clearStoredSessions(storage: BrowserStorageLike | undefined, scope: PlaygroundStorageScope): void {
  if (!storage || !scope.userId.trim()) return;
  try {
    const keys = playgroundStorageKeys(scope);
    storage.removeItem(keys.sessions);
    storage.removeItem(keys.activeSession);
  } catch {
    // ignore storage errors
  }
}

export function loadPresets(
  storage: BrowserStorageLike | undefined,
  scope: PlaygroundStorageScope
): PlaygroundParameterPreset[] {
  if (!storage || !scope.userId.trim()) return [];
  try {
    const keys = playgroundStorageKeys(scope);
    return parsePresets(storage.getItem(keys.presets));
  } catch {
    return [];
  }
}

export function savePresetsList(
  storage: BrowserStorageLike | undefined,
  scope: PlaygroundStorageScope,
  presets: readonly PlaygroundParameterPreset[]
): boolean {
  if (!storage || !scope.userId.trim()) return false;
  try {
    const keys = playgroundStorageKeys(scope);
    storage.setItem(keys.presets, JSON.stringify(presets));
    return true;
  } catch {
    return false;
  }
}
