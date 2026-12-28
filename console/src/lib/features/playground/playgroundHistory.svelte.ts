import { authLifecycle } from '#lib/session/lifecycle.js';
import {
  clearStoredSessions,
  deriveSessionTitle,
  enforceSessionLimit,
  generateStorageId,
  loadActiveSessionId,
  loadPresets,
  loadSavedSessions,
  sanitizeSessionSnapshotForStorage,
  saveActiveSessionId,
  savePresetsList,
  saveSessionsList,
  sessionRouteSummary,
  type BrowserStorageLike,
  type PlaygroundParameterPreset,
  type PlaygroundPresetParams,
  type PlaygroundSavedSession,
  type PlaygroundSessionSnapshot
} from './playgroundStorage';

export type PlaygroundHistoryHost = {
  readSnapshot: () => PlaygroundSessionSnapshot;
  applySnapshot: (snapshot: PlaygroundSessionSnapshot) => void;
  resetToBlank: () => void;
  readPresetParams: () => PlaygroundPresetParams;
  applyPresetParams: (params: PlaygroundPresetParams) => void;
  hasExplicitLaunchParams: boolean;
};

function defaultStorage(): BrowserStorageLike | undefined {
  try {
    return globalThis.localStorage;
  } catch {
    return undefined;
  }
}

export class PlaygroundHistoryState {
  private readonly getStorage: () => BrowserStorageLike | undefined;
  private userId = $state<string | null>(null);
  private suspendDepth = 0;
  private lastSavedFingerprint = '';

  sessions = $state<PlaygroundSavedSession[]>([]);
  activeSessionId = $state<string | null>(null);
  presets = $state<PlaygroundParameterPreset[]>([]);
  activePresetId = $state<string | null>(null);
  recentsOpen = $state(false);
  searchQuery = $state('');
  storageNotice = $state('');

  activeSession = $derived(this.sessions.find((session) => session.id === this.activeSessionId) ?? null);
  activePreset = $derived(this.presets.find((preset) => preset.id === this.activePresetId) ?? null);
  canPersist = $derived(Boolean(this.userId));

  filteredSessions = $derived.by(() => {
    const query = this.searchQuery.trim().toLowerCase();
    const list = query
      ? this.sessions.filter((session) => {
          if (session.title.toLowerCase().includes(query)) return true;
          if (sessionRouteSummary(session.snapshot).toLowerCase().includes(query)) return true;
          if (session.snapshot.systemPrompt.toLowerCase().includes(query)) return true;
          if (session.snapshot.messages.some((msg) => msg.content.toLowerCase().includes(query))) return true;
          if (
            session.snapshot.compare.lanes.some(
              (lane) =>
                lane.model.toLowerCase().includes(query) ||
                lane.messages.some((msg) => msg.content.toLowerCase().includes(query))
            )
          ) {
            return true;
          }
          return false;
        })
      : [...this.sessions];

    return list.sort((a, b) => {
      if (a.pinned !== b.pinned) return a.pinned ? -1 : 1;
      return b.updatedAt - a.updatedAt;
    });
  });

  constructor(
    private readonly host: PlaygroundHistoryHost,
    getStorage: () => BrowserStorageLike | undefined = defaultStorage
  ) {
    this.getStorage = getStorage;
    this.hydrateForCurrentPrincipal(!host.hasExplicitLaunchParams);
  }

  private get scope() {
    return this.userId ? { userId: this.userId } : null;
  }

  private withSuspendedAutosave(fn: () => void): void {
    this.suspendDepth += 1;
    try {
      fn();
    } finally {
      this.suspendDepth -= 1;
    }
  }

  private hydrateForCurrentPrincipal(restoreActive: boolean): void {
    const currentUserId = authLifecycle.snapshot().user?.id ?? null;
    this.userId = currentUserId;
    this.activePresetId = null;
    this.storageNotice = '';
    this.lastSavedFingerprint = '';

    if (!currentUserId) {
      this.sessions = [];
      this.presets = [];
      this.activeSessionId = null;
      return;
    }

    const storage = this.getStorage();
    const scope = { userId: currentUserId };
    this.sessions = loadSavedSessions(storage, scope);
    this.presets = loadPresets(storage, scope);

    if (!restoreActive) {
      this.activeSessionId = null;
      return;
    }

    const storedActiveId = loadActiveSessionId(storage, scope);
    const target =
      (storedActiveId ? this.sessions.find((session) => session.id === storedActiveId) : null) ??
      (storedActiveId === null ? (this.sessions[0] ?? null) : null);

    if (target) {
      this.activeSessionId = target.id;
      this.withSuspendedAutosave(() => {
        this.host.applySnapshot(target.snapshot);
      });
      this.lastSavedFingerprint = JSON.stringify(target.snapshot);
    } else {
      this.activeSessionId = null;
    }
  }

  resetForPrincipalChange = () => {
    const previousUserId = this.userId;
    const nextUserId = authLifecycle.snapshot().user?.id ?? null;
    this.recentsOpen = false;
    this.searchQuery = '';
    this.storageNotice = '';
    this.activePresetId = null;
    this.lastSavedFingerprint = '';

    const preserveInitialLaunch = previousUserId === null && nextUserId !== null && this.host.hasExplicitLaunchParams;

    if (!nextUserId) {
      this.userId = null;
      this.sessions = [];
      this.presets = [];
      this.activeSessionId = null;
      this.withSuspendedAutosave(() => {
        this.host.resetToBlank();
      });
      return;
    }

    if (!preserveInitialLaunch) {
      this.withSuspendedAutosave(() => {
        this.host.resetToBlank();
      });
    }

    this.hydrateForCurrentPrincipal(!preserveInitialLaunch);
  };

  dismissStorageNotice = () => {
    this.storageNotice = '';
  };

  saveActiveSnapshot(snapshot: PlaygroundSessionSnapshot, isNonEmpty: boolean): void {
    if (this.suspendDepth > 0) return;
    const scope = this.scope;
    if (!scope) return;

    const { snapshot: sanitized, omittedImagesCount } = sanitizeSessionSnapshotForStorage(snapshot);
    const fingerprint = JSON.stringify(sanitized);
    if (fingerprint === this.lastSavedFingerprint) return;

    if (!this.activeSessionId && !isNonEmpty) return;

    const now = Date.now();
    const existing = this.activeSessionId
      ? (this.sessions.find((session) => session.id === this.activeSessionId) ?? null)
      : null;

    const id = existing?.id ?? generateStorageId('session');
    const title = existing?.customTitle ? existing.title : deriveSessionTitle(sanitized);

    const updatedSession: PlaygroundSavedSession = {
      id,
      title,
      customTitle: existing?.customTitle ?? false,
      pinned: existing?.pinned ?? false,
      viewMode: sanitized.viewMode,
      createdAt: existing?.createdAt ?? now,
      updatedAt: now,
      snapshot: sanitized,
      ...(omittedImagesCount > 0 ? { omittedImagesCount } : {})
    };

    const nextList = [updatedSession, ...this.sessions.filter((session) => session.id !== id)];
    const { sessions: capped } = enforceSessionLimit(nextList);

    const storage = this.getStorage();
    const result = saveSessionsList(storage, scope, capped);
    this.sessions = loadSavedSessions(storage, scope);
    if (this.sessions.length === 0 && result.ok) {
      this.sessions = capped;
    }
    this.activeSessionId = id;
    saveActiveSessionId(storage, scope, id);
    this.lastSavedFingerprint = fingerprint;

    if (omittedImagesCount > 0) {
      this.storageNotice =
        omittedImagesCount === 1
          ? 'An oversized inline image was omitted from local browser history to stay within storage limits.'
          : `${omittedImagesCount} oversized inline images were omitted from local browser history to stay within storage limits.`;
    } else if (result.notice) {
      this.storageNotice = result.notice;
    }
  }

  resumeSession = (id: string) => {
    const scope = this.scope;
    const target = this.sessions.find((session) => session.id === id);
    if (!target) return;

    this.activeSessionId = target.id;
    this.activePresetId = null;
    this.withSuspendedAutosave(() => {
      this.host.applySnapshot(target.snapshot);
    });
    this.lastSavedFingerprint = JSON.stringify(target.snapshot);
    if (scope) {
      saveActiveSessionId(this.getStorage(), scope, target.id);
    }
  };

  startNewSession = () => {
    const scope = this.scope;
    this.activeSessionId = null;
    this.activePresetId = null;
    this.storageNotice = '';
    this.withSuspendedAutosave(() => {
      this.host.resetToBlank();
    });
    this.lastSavedFingerprint = '';
    if (scope) {
      saveActiveSessionId(this.getStorage(), scope, null);
    }
  };

  renameSession = (id: string, nextTitle: string) => {
    const scope = this.scope;
    if (!scope) return;
    const trimmed = nextTitle.trim();
    const nextList = this.sessions.map((session) => {
      if (session.id !== id) return session;
      if (!trimmed) {
        return { ...session, title: deriveSessionTitle(session.snapshot), customTitle: false, updatedAt: Date.now() };
      }
      return { ...session, title: trimmed, customTitle: true, updatedAt: Date.now() };
    });
    const result = saveSessionsList(this.getStorage(), scope, nextList);
    this.sessions = nextList;
    if (result.notice) this.storageNotice = result.notice;
  };

  togglePinSession = (id: string) => {
    const scope = this.scope;
    if (!scope) return;
    const nextList = this.sessions.map((session) =>
      session.id === id ? { ...session, pinned: !session.pinned } : session
    );
    const result = saveSessionsList(this.getStorage(), scope, nextList);
    this.sessions = nextList;
    if (result.notice) this.storageNotice = result.notice;
  };

  duplicateSession = (id: string): PlaygroundSavedSession | null => {
    const scope = this.scope;
    if (!scope) return null;
    const source = this.sessions.find((session) => session.id === id);
    if (!source) return null;

    const now = Date.now();
    const copy: PlaygroundSavedSession = {
      id: generateStorageId('session'),
      title: `${source.title} (copy)`,
      customTitle: true,
      pinned: false,
      viewMode: source.viewMode,
      createdAt: now,
      updatedAt: now,
      snapshot: sanitizeSessionSnapshotForStorage(source.snapshot).snapshot
    };

    const { sessions: capped } = enforceSessionLimit([copy, ...this.sessions]);
    const storage = this.getStorage();
    const result = saveSessionsList(storage, scope, capped);
    this.sessions = capped;
    this.activeSessionId = copy.id;
    saveActiveSessionId(storage, scope, copy.id);
    this.withSuspendedAutosave(() => {
      this.host.applySnapshot(copy.snapshot);
    });
    this.lastSavedFingerprint = JSON.stringify(copy.snapshot);
    if (result.notice) this.storageNotice = result.notice;
    return copy;
  };

  deleteSession = (id: string) => {
    const scope = this.scope;
    if (!scope) return;
    const storage = this.getStorage();
    const nextList = this.sessions.filter((session) => session.id !== id);
    saveSessionsList(storage, scope, nextList);
    this.sessions = nextList;

    if (this.activeSessionId === id) {
      this.activeSessionId = null;
      this.lastSavedFingerprint = '';
      saveActiveSessionId(storage, scope, null);
      this.withSuspendedAutosave(() => {
        this.host.resetToBlank();
      });
    }
  };

  clearAllSessions = () => {
    const scope = this.scope;
    if (!scope) return;
    clearStoredSessions(this.getStorage(), scope);
    this.sessions = [];
    this.activeSessionId = null;
    this.storageNotice = '';
    this.lastSavedFingerprint = '';
    this.withSuspendedAutosave(() => {
      this.host.resetToBlank();
    });
  };

  savePreset = (name: string): PlaygroundParameterPreset | null => {
    const scope = this.scope;
    const trimmed = name.trim();
    if (!scope || !trimmed) return null;

    const now = Date.now();
    const params = this.host.readPresetParams();
    const preset: PlaygroundParameterPreset = {
      id: generateStorageId('preset'),
      name: trimmed,
      createdAt: now,
      updatedAt: now,
      params
    };
    const nextPresets = [preset, ...this.presets];
    const saved = savePresetsList(this.getStorage(), scope, nextPresets);
    if (!saved) {
      this.storageNotice = 'Browser storage is full. Parameter preset could not be saved.';
      return null;
    }
    this.presets = nextPresets;
    this.activePresetId = preset.id;
    return preset;
  };

  applyPreset = (id: string): boolean => {
    const preset = this.presets.find((item) => item.id === id);
    if (!preset) return false;
    this.activePresetId = preset.id;
    this.host.applyPresetParams(preset.params);
    return true;
  };

  renamePreset = (id: string, nextName: string): boolean => {
    const scope = this.scope;
    const trimmed = nextName.trim();
    if (!scope || !trimmed) return false;
    if (!this.presets.some((item) => item.id === id)) return false;

    const now = Date.now();
    const nextPresets = this.presets.map((item) =>
      item.id === id ? { ...item, name: trimmed, updatedAt: now } : item
    );
    const saved = savePresetsList(this.getStorage(), scope, nextPresets);
    if (!saved) {
      this.storageNotice = 'Browser storage is full. Parameter preset could not be renamed.';
      return false;
    }
    this.presets = nextPresets;
    return true;
  };

  deletePreset = (id: string): boolean => {
    const scope = this.scope;
    if (!scope) return false;
    const nextPresets = this.presets.filter((item) => item.id !== id);
    const saved = savePresetsList(this.getStorage(), scope, nextPresets);
    if (!saved) return false;
    this.presets = nextPresets;
    if (this.activePresetId === id) {
      this.activePresetId = null;
    }
    return true;
  };
}
