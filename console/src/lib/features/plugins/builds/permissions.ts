import type { Validation } from '#lib/editing/validation.js';
import type { Permissions } from './api.js';

export const serverFields = { egress_mode: 'mode', allowed_origins: 'origins' } as const;
export type NetworkField = (typeof serverFields)[keyof typeof serverFields];

export function validatePermissions(
  mode: Permissions['egress_mode'],
  origins: string[]
): Validation<Permissions, NetworkField> {
  if (mode === 'public_https') return { ok: true, value: { egress_mode: mode, allowed_origins: [] } };
  const allowed_origins = origins.map((origin) => origin.trim());
  const normalized = allowed_origins.map((origin) => {
    if (
      !/^https?:\/\/[^/?#@%\\*\s:]+(:[1-9]\d*)?$/.test(origin) &&
      !/^https?:\/\/\[[a-fA-F0-9:.]+\](:[1-9]\d*)?$/.test(origin)
    )
      return null;
    const url = URL.parse(origin);
    if (!url || url.hostname.endsWith('.')) return null;
    if (
      url.protocol === 'http:' &&
      (!/^(localhost|127\.\d+\.\d+\.\d+|\[::1\])$/.test(url.hostname) || !/:\d+$/.test(origin))
    )
      return null;
    return url.origin;
  });
  if (normalized.includes(null))
    return {
      ok: false,
      fieldErrors: { origins: 'Enter an exact HTTPS origin without a path, or a loopback HTTP origin with a port.' }
    };
  if (new Set(normalized).size !== normalized.length)
    return { ok: false, fieldErrors: { origins: 'List each origin only once.' } };
  return { ok: true, value: { egress_mode: mode, allowed_origins } };
}
