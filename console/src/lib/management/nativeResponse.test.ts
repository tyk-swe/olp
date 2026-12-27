import { describe, expect, it } from 'vitest';
import { stringifyNativeJSON } from '#lib/nativeJson.js';
import { parseManagementJSON } from './nativeResponse';

describe('management native responses', () => {
  it('preserves native projections without ES2025 JSON.rawJSON', () => {
    const jsonGlobal = JSON as typeof JSON & { rawJSON?: unknown };
    const descriptor = Object.getOwnPropertyDescriptor(jsonGlobal, 'rawJSON');
    Object.defineProperty(jsonGlobal, 'rawJSON', { value: undefined, configurable: true, writable: true });
    try {
      const source = '{"status":200,"configuration":{"limit":9007199254740993,"rate":1.2500e+2}}';
      const managed = parseManagementJSON(source, [['configuration']]) as { status: number; configuration: unknown };
      expect(managed.status).toBe(200);
      expect(stringifyNativeJSON(managed.configuration)).toBe('{"limit":9007199254740993,"rate":1.2500e+2}');
    } finally {
      if (descriptor) Object.defineProperty(jsonGlobal, 'rawJSON', descriptor);
      else delete jsonGlobal.rawJSON;
    }
  });
});
