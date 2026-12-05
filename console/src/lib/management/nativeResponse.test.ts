import { describe, expect, it } from 'vitest';
import {
  nativeAt,
  nativeObject,
  snapshotNativeJSON,
  stringifyNativeJSON
} from '#lib/nativeJson.js';
import { parseManagementJSON } from './nativeResponse';

describe('management native responses', () => {
  it('keeps native configuration and result numbers exact while decoding management scalars', () => {
    const parsed = parseManagementJSON(
      '{"status":429,"configuration":{"kind":"custom","auth_mode":"header","limit":9007199254740993},"result":{"response":{"amount":9007199254740993},"output_text":"","tool_calls":[],"routing":{},"latency_ms":3}}',
      [['configuration'], ['result', 'response']]
    );

    expect(nativeObject(parsed)).toBe(true);
    if (!nativeObject(parsed)) return;
    expect(parsed.status).toBe(429);
    expect(stringifyNativeJSON(parsed.configuration)).toContain(
      '"limit":9007199254740993'
    );
    expect(
      stringifyNativeJSON(snapshotNativeJSON(parsed.configuration))
    ).toContain('"limit":9007199254740993');
    expect(stringifyNativeJSON(nativeAt(parsed, ['result', 'response']))).toBe(
      '{"amount":9007199254740993}'
    );
    expect(nativeAt(parsed, ['result', 'latency_ms'])).toBe(3);
    expect(Object.isFrozen(parsed.configuration)).toBe(true);
  });

  it('preserves native projections without ES2025 JSON.rawJSON', () => {
    const jsonGlobal = JSON as typeof JSON & { rawJSON?: unknown };
    const descriptor = Object.getOwnPropertyDescriptor(jsonGlobal, 'rawJSON');
    Object.defineProperty(jsonGlobal, 'rawJSON', {
      value: undefined,
      configurable: true,
      writable: true
    });
    try {
      const source =
        '{"status":200,"configuration":{"limit":9007199254740993,"rate":1.2500e+2}}';
      const managed = parseManagementJSON(source, [['configuration']]) as {
        status: number;
        configuration: unknown;
      };
      expect(managed.status).toBe(200);
      expect(stringifyNativeJSON(managed.configuration)).toBe(
        '{"limit":9007199254740993,"rate":1.2500e+2}'
      );
    } finally {
      if (descriptor) Object.defineProperty(jsonGlobal, 'rawJSON', descriptor);
      else delete jsonGlobal.rawJSON;
    }
  });
});
