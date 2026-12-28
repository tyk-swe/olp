import { describe, expect, it } from 'vitest';
import {
  MAX_PLAYGROUND_SESSIONS,
  clearStoredSessions,
  deriveSessionTitle,
  enforceSessionLimit,
  loadActiveSessionId,
  loadPresets,
  loadSavedSessions,
  playgroundStorageKeys,
  sanitizeSessionSnapshotForStorage,
  saveActiveSessionId,
  savePresetsList,
  saveSessionsList,
  type BrowserStorageLike,
  type PlaygroundParameterPreset,
  type PlaygroundSavedSession,
  type PlaygroundSessionSnapshot
} from './playgroundStorage';

function createMemoryStorage(
  options: { maxBytes?: number; failWrites?: boolean } = {}
): BrowserStorageLike & { dump: () => Record<string, string> } {
  const store = new Map<string, string>();
  return {
    getItem(key: string) {
      return store.get(key) ?? null;
    },
    setItem(key: string, value: string) {
      if (options.failWrites) {
        throw new DOMException('Quota exceeded', 'QuotaExceededError');
      }
      if (options.maxBytes !== undefined) {
        let total = value.length;
        for (const [existingKey, existingValue] of store.entries()) {
          if (existingKey !== key) total += existingValue.length;
        }
        if (total > options.maxBytes) {
          throw new DOMException('Quota exceeded', 'QuotaExceededError');
        }
      }
      store.set(key, value);
    },
    removeItem(key: string) {
      store.delete(key);
    },
    dump() {
      return Object.fromEntries(store.entries());
    }
  };
}

function makeSnapshot(overrides: Partial<PlaygroundSessionSnapshot> = {}): PlaygroundSessionSnapshot {
  return {
    viewMode: 'single',
    composer: 'basic',
    mode: 'text',
    operation: 'generation',
    surface: 'openai',
    model: 'support-chat',
    input: '',
    inputAttachments: [],
    systemPrompt: '',
    messages: [],
    rawJson: '{}',
    templateKey: 'openai-chat',
    nativeDialect: '',
    inspectDialect: '',
    temperature: '',
    topP: '',
    maxOutputTokens: '',
    routing: '{}',
    toolsJson: '[]',
    toolChoice: 'auto',
    responseFormat: 'json_schema',
    toolSource: 'inline',
    selectedMcpServerIds: [],
    selectedToolsetIds: [],
    toolExecutionMode: 'validate',
    maxIterations: '5',
    maxToolCalls: '16',
    schemaJson: '{}',
    audioPrompt: '',
    audioTemperature: '',
    audioFormat: 'json',
    compare: {
      lanes: [
        { id: 'lane-1', model: '', messages: [], showRawFrames: false },
        { id: 'lane-2', model: '', messages: [], showRawFrames: false }
      ],
      followUpInput: '',
      streamEnabled: true,
      settingsCollapsed: false
    },
    ...overrides
  };
}

function makeSession(index: number, overrides: Partial<PlaygroundSavedSession> = {}): PlaygroundSavedSession {
  return {
    id: `session-${index}`,
    title: `Session ${index}`,
    customTitle: false,
    pinned: false,
    viewMode: 'single',
    createdAt: 1_000 + index,
    updatedAt: 1_000 + index,
    snapshot: makeSnapshot({ model: `route-${index}` }),
    ...overrides
  };
}

describe('playgroundStorage', () => {
  it('partitions keys by both user ID and installation origin', () => {
    const a1 = playgroundStorageKeys({ userId: 'user-a', origin: 'https://console-1.example.com' });
    const b1 = playgroundStorageKeys({ userId: 'user-b', origin: 'https://console-1.example.com' });
    const a2 = playgroundStorageKeys({ userId: 'user-a', origin: 'https://console-2.example.com' });

    expect(a1.sessions).not.toBe(b1.sessions);
    expect(a1.sessions).not.toBe(a2.sessions);
    expect(a1.presets).not.toBe(b1.presets);
    expect(a1.activeSession).not.toBe(b1.activeSession);
  });

  it('derives titles from first user message, then system prompt, then route slug', () => {
    expect(
      deriveSessionTitle(
        makeSnapshot({
          messages: [
            { role: 'assistant', content: 'Hello!' },
            { role: 'user', content: '   Explain   rate   limiting   policies  ' }
          ],
          systemPrompt: 'System prompt'
        })
      )
    ).toBe('Explain rate limiting policies');

    expect(deriveSessionTitle(makeSnapshot({ systemPrompt: 'You are a concise incident responder.' }))).toBe(
      'You are a concise incident responder.'
    );

    expect(
      deriveSessionTitle(
        makeSnapshot({
          viewMode: 'compare',
          compare: {
            lanes: [
              { id: 'lane-1', model: 'fast-route', messages: [], showRawFrames: false },
              { id: 'lane-2', model: 'accurate-route', messages: [], showRawFrames: false }
            ],
            followUpInput: '',
            streamEnabled: true,
            settingsCollapsed: false
          }
        })
      )
    ).toBe('Compare: fast-route vs accurate-route');

    expect(deriveSessionTitle(makeSnapshot({ model: '' }))).toBe('Untitled session');
  });

  it('enforces the 100-session limit and evicts oldest non-pinned sessions first', () => {
    const sessions: PlaygroundSavedSession[] = [];
    for (let i = 1; i <= MAX_PLAYGROUND_SESSIONS + 5; i += 1) {
      sessions.push(makeSession(i, { pinned: i === 1 || i === 2, updatedAt: i * 100 }));
    }

    const { sessions: kept, evictedCount } = enforceSessionLimit(sessions);
    expect(kept).toHaveLength(MAX_PLAYGROUND_SESSIONS);
    expect(evictedCount).toBe(5);
    // Pinned oldest sessions (1 and 2) must survive; oldest non-pinned (3..7) are evicted.
    const keptIds = new Set(kept.map((item) => item.id));
    expect(keptIds.has('session-1')).toBe(true);
    expect(keptIds.has('session-2')).toBe(true);
    expect(keptIds.has('session-3')).toBe(false);
    expect(keptIds.has('session-7')).toBe(false);
    expect(keptIds.has('session-8')).toBe(true);
    expect(keptIds.has(`session-${MAX_PLAYGROUND_SESSIONS + 5}`)).toBe(true);
  });

  it('omits oversized inline base64 images while keeping external https image URLs', () => {
    const hugeBase64 = `data:image/png;base64,${'A'.repeat(90_000)}`;
    const externalUrl = 'https://example.com/diagram.png';
    const snapshot = makeSnapshot({
      inputAttachments: [
        { url: hugeBase64, mime_type: 'image/png', filename: 'large.png' },
        { url: externalUrl, filename: 'diagram.png' }
      ],
      messages: [
        {
          role: 'user',
          content: 'Describe these',
          attachments: [{ url: hugeBase64, mime_type: 'image/png', filename: 'turn.png' }]
        }
      ]
    });

    const sanitized = sanitizeSessionSnapshotForStorage(snapshot);
    expect(sanitized.omittedImagesCount).toBe(2);
    expect(sanitized.snapshot.inputAttachments).toEqual([{ url: externalUrl, filename: 'diagram.png' }]);
    expect(sanitized.snapshot.messages[0]?.attachments).toBeUndefined();
  });

  it('recovers from QuotaExceededError by stripping inline images and evicting oldest non-pinned sessions', () => {
    const storage = createMemoryStorage({ maxBytes: 4_000 });
    const scope = { userId: 'user-quota', origin: 'https://console.example.com' };
    const sessions = [
      makeSession(1, { updatedAt: 100 }),
      makeSession(2, { updatedAt: 200 }),
      makeSession(3, { updatedAt: 300 }),
      makeSession(4, { updatedAt: 400 }),
      makeSession(5, { updatedAt: 500 })
    ];

    const result = saveSessionsList(storage, scope, sessions);
    expect(result.ok).toBe(true);
    expect(result.evictedCount).toBeGreaterThan(0);
    const loaded = loadSavedSessions(storage, scope);
    expect(loaded.length).toBeGreaterThan(0);
    expect(loaded[0]?.id).toBe('session-5');

    const fullStorage = createMemoryStorage({ failWrites: true });
    const failed = saveSessionsList(fullStorage, scope, [makeSession(1)]);
    expect(failed.ok).toBe(false);
    expect(failed.notice).toContain('Browser storage is full');
  });

  it('never writes publicApiKey or audioFiles into browser storage', () => {
    const storage = createMemoryStorage();
    const scope = { userId: 'user-secret', origin: 'https://console.example.com' };
    const pollutedSnapshot = {
      ...makeSnapshot({ model: 'secure-route' }),
      publicApiKey: 'sk-live-super-secret-key',
      audioFiles: [{ name: 'recording.mp3' }]
    } as unknown as PlaygroundSessionSnapshot;

    const result = saveSessionsList(storage, scope, [makeSession(1, { snapshot: pollutedSnapshot })]);
    expect(result.ok).toBe(true);
    const serialized = JSON.stringify(storage.dump());
    expect(serialized).not.toContain('sk-live-super-secret-key');
    expect(serialized).not.toContain('publicApiKey');
    expect(serialized).not.toContain('audioFiles');
  });

  it('persists and clears sessions, active session pointer, and presets cleanly', () => {
    const storage = createMemoryStorage();
    const scope = { userId: 'user-1', origin: 'https://console.example.com' };

    saveSessionsList(storage, scope, [makeSession(1)]);
    saveActiveSessionId(storage, scope, 'session-1');
    expect(loadSavedSessions(storage, scope)).toHaveLength(1);
    expect(loadActiveSessionId(storage, scope)).toBe('session-1');

    const preset: PlaygroundParameterPreset = {
      id: 'preset-1',
      name: 'Low temp JSON',
      createdAt: 1000,
      updatedAt: 1000,
      params: {
        surface: 'anthropic',
        mode: 'structured',
        temperature: '0.2',
        topP: '0.9',
        maxOutputTokens: '1024',
        routing: '{"prefer":"lowest_latency"}',
        responseFormat: 'json_object',
        schemaJson: '{}',
        toolsJson: '[]',
        toolChoice: 'auto',
        toolSource: 'mcp_servers',
        selectedMcpServerIds: ['srv-1'],
        selectedToolsetIds: [],
        toolExecutionMode: 'validate',
        maxIterations: '4',
        maxToolCalls: '10'
      }
    };
    expect(savePresetsList(storage, scope, [preset])).toBe(true);
    expect(loadPresets(storage, scope)).toEqual([preset]);

    clearStoredSessions(storage, scope);
    expect(loadSavedSessions(storage, scope)).toEqual([]);
    expect(loadActiveSessionId(storage, scope)).toBeNull();
    // Presets remain intact when sessions are cleared.
    expect(loadPresets(storage, scope)).toHaveLength(1);
  });
});
