export function validRouteSlug(value: string): boolean {
  return /^[A-Za-z0-9][A-Za-z0-9._:@/-]{0,255}$/.test(value.trim());
}
