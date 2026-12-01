export function isApplePlatform(): boolean {
  return /(Mac|iPhone|iPad)/i.test(globalThis.navigator?.userAgent ?? '');
}
