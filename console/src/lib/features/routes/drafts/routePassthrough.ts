import type { components } from '#lib/management/schema.js';

export type PassthroughConfig = components['schemas']['PassthroughConfig'];

export function emptyPassthrough(): PassthroughConfig {
  return {
    dialect: 'bound-native',
    methods: ['GET'],
    paths: ['/v1/*'],
    query: [],
    headers: [],
    acknowledge_opaque_unmetered: false
  };
}

export function canonicalHeaderName(header: string): string {
  return header
    .trim()
    .toLowerCase()
    .replace(/(^|-)([a-z])/g, (_, prefix: string, letter: string) => prefix + letter.toUpperCase());
}

export function parsePassthroughLines(text: string): string[] {
  return text
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter((line) => line !== '');
}

export function parsePassthroughHeaders(text: string): string[] {
  return [...new Set(parsePassthroughLines(text).map(canonicalHeaderName))];
}

export function validatePassthroughConfig(config: PassthroughConfig | null | undefined): string | null {
  if (!config) return null;
  if (!config.acknowledge_opaque_unmetered)
    return 'Pass-through requires acknowledging opaque provider state and unmetered work.';
  if (!config.dialect.trim()) return 'Enter a pass-through dialect.';
  if (!config.methods.length) return 'Choose a pass-through method.';
  if (!config.paths.length || config.paths.some((path) => !path.startsWith('/')))
    return 'Enter at least one path starting with /.';
  return null;
}
