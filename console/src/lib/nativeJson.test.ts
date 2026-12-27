import { describe, expect, it } from 'vitest';
import {
  IncompleteJSON,
  NativeNumber,
  nativeAt,
  nativeIssue,
  parseNativeJSON,
  renderNativeDraft,
  replaceNative,
  snapshotNativeJSON,
  stringifyNativeJSON
} from './nativeJson';

describe('native JSON documents', () => {
  it.each([
    '{"key":1,"key":2}',
    '{"key":1,"\\u006bey":2}',
    '{"outer":[{"key":1,"key":2}]}',
    '{"key":}',
    '{"key" 1}',
    '{"key":1,}',
    '[1,]',
    'true false',
    '"unterminated'
  ])('rejects ambiguous or invalid JSON %s', (source) => {
    expect(() => parseNativeJSON(source)).toThrow();
  });

  it('rejects oversized and excessively nested documents', () => {
    expect(() => parseNativeJSON(`"${'a'.repeat(4 * 1024 * 1024)}"`)).toThrow('4 MiB');
    expect(() => parseNativeJSON(`${'['.repeat(130)}0${']'.repeat(130)}`)).toThrow('nesting');
  });

  it('treats special object member names as document data', () => {
    const original = parseNativeJSON('{"__proto__":{"safe":true},"constructor":"value"}');
    const edited = replaceNative(original, ['__proto__', 'safe'], false);

    expect(nativeAt(edited, ['__proto__', 'safe'])).toBe(false);
    expect(nativeAt(edited, ['constructor'])).toBe('value');
    expect(stringifyNativeJSON(edited)).toBe('{"__proto__":{"safe":false},"constructor":"value"}');
    expect(({} as { safe?: boolean }).safe).toBeUndefined();
  });

  it('owns a frozen submission independently of subsequent form edits', () => {
    const original = parseNativeJSON('{"items":[{"amount":9007199254740993}]}');
    const snapshot = snapshotNativeJSON(original);
    const changed = replaceNative(original, ['items'], []);

    expect(stringifyNativeJSON(snapshot)).toBe('{"items":[{"amount":9007199254740993}]}');
    expect(stringifyNativeJSON(changed)).toBe('{"items":[]}');
    expect(Object.isFrozen(snapshot)).toBe(true);
    expect(Object.isFrozen(nativeAt(snapshot, ['items']))).toBe(true);
    expect(() => snapshotNativeJSON(new Date())).toThrow('JSON values');
  });

  it('displays an incomplete draft while refusing to submit it', () => {
    const draft = { nested: [new IncompleteJSON('{"value":', 'Finish the value')] };

    expect(nativeIssue(draft)).toBe('Finish the value');
    expect(nativeIssue({ nested: [true, null] })).toBeNull();
    expect(renderNativeDraft(draft)).toContain('{"value":');
    expect(() => stringifyNativeJSON(draft)).toThrow('Finish the value');
  });

  it('rejects values that cannot be submitted as JSON', () => {
    expect(() => stringifyNativeJSON(Number.POSITIVE_INFINITY)).toThrow('Non-finite');
    expect(() => stringifyNativeJSON(undefined)).toThrow('JSON value');
  });

  it('parses and serializes losslessly without ES2025 JSON.rawJSON', () => {
    const jsonGlobal = JSON as typeof JSON & { rawJSON?: unknown };
    const descriptor = Object.getOwnPropertyDescriptor(jsonGlobal, 'rawJSON');
    Object.defineProperty(jsonGlobal, 'rawJSON', { value: undefined, configurable: true, writable: true });
    try {
      const source = '{"status":200,"configuration":{"limit":9007199254740993,"rate":1.2500e+2}}';
      const parsed = parseNativeJSON(source);
      expect(stringifyNativeJSON(parsed)).toBe(source);

      expect(() => JSON.stringify(new NativeNumber('42'))).toThrow('stringifyNativeJSON');
    } finally {
      if (descriptor) Object.defineProperty(jsonGlobal, 'rawJSON', descriptor);
      else delete jsonGlobal.rawJSON;
    }
  });

  it('parses large literal arrays in linear time', () => {
    const count = 50_000;
    const source = `[${Array.from({ length: count }, (_, index) => String(index)).join(',')}]`;
    const parsed = parseNativeJSON(source);
    expect(Array.isArray(parsed)).toBe(true);
    expect((parsed as unknown[]).length).toBe(count);
    expect(String((parsed as unknown[])[count - 1])).toBe(String(count - 1));
  });
});
