import { expect, it } from 'vitest';
import {
  parsePassthroughHeaders,
  parsePassthroughLines,
  validatePassthroughConfig,
  type PassthroughConfig
} from './routePassthrough.js';

const valid: PassthroughConfig = {
  dialect: 'bound-native',
  methods: ['GET', 'POST'],
  paths: ['/v1/widgets/*'],
  query: ['limit'],
  headers: ['X-Widget-Mode'],
  acknowledge_opaque_unmetered: true
};

it('accepts a governed pass-through binding', () => {
  expect(validatePassthroughConfig(valid)).toBeNull();
  expect(validatePassthroughConfig(null)).toBeNull();
});

it.each([
  [{ ...valid, acknowledge_opaque_unmetered: false }, 'acknowledg'],
  [{ ...valid, methods: [] }, 'method'],
  [{ ...valid, paths: ['v1/widgets'] }, 'path'],
  [{ ...valid, dialect: '' }, 'dialect']
])('refuses %o', (config, fragment) => {
  expect(validatePassthroughConfig(config as PassthroughConfig)?.toLowerCase()).toContain(fragment);
});

it('leaves provider-specific header and query rules to the server', () => {
  expect(validatePassthroughConfig({ ...valid, headers: ['Connection'], query: ['filter[name]'] })).toBeNull();
});

it('parses one entry per line without blanks and canonicalizes header names', () => {
  expect(parsePassthroughLines('/v1/*\n\n /v1/status \n')).toEqual(['/v1/*', '/v1/status']);
  expect(parsePassthroughHeaders('anthropic-beta\n x-widget-mode \nAnthropic-Beta\n')).toEqual([
    'Anthropic-Beta',
    'X-Widget-Mode'
  ]);
  expect(validatePassthroughConfig({ ...valid, headers: ['anthropic-beta', 'x-widget-mode'] })).toBeNull();
});
