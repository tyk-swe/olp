import {
  NativeNumber,
  freezeNative,
  nativeEntries,
  nativeObject,
  nativeObjectFromEntries,
  opaqueNativeObject,
  parseNativeJSON,
  type NativePath,
  type NativeValue
} from '#lib/nativeJson.js';

export function parseManagementJSON(
  source: string,
  nativePaths: readonly NativePath[] = [],
  maxBytes?: number
): unknown {
  const normalize = (
    value: NativeValue,
    path: readonly (string | number)[]
  ): NativeValue => {
    if (
      nativePaths.some(
        (nativePath) =>
          nativePath.length === path.length &&
          nativePath.every(
            (part, index) =>
              part === path[index] ||
              (part === '*' && typeof path[index] === 'number')
          )
      )
    )
      return nativeObject(value)
        ? opaqueNativeObject(value)
        : freezeNative(value);
    if (value instanceof NativeNumber) return Number(value.source);
    if (Array.isArray(value))
      return value.map((item, index) => normalize(item, [...path, index]));
    if (!nativeObject(value)) return value;
    const entries = nativeEntries(value).map(
      ([key, child]) => [key, normalize(child, [...path, key])] as const
    );
    return nativeObjectFromEntries(entries);
  };
  return normalize(parseNativeJSON(source, maxBytes), []);
}
