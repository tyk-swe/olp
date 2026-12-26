import { describe, expect, it } from 'vitest';
import { formatFilterStatus } from './filterStatus.js';

describe('formatFilterStatus', () => {
  it('formats zero-match counts with default and custom labels', () => {
    expect(formatFilterStatus({ count: 0 })).toBe('No matching results');
    expect(formatFilterStatus({ count: 0, itemLabel: ['route', 'routes'] })).toBe('No matching routes');
    expect(formatFilterStatus({ count: 0, filtering: false, itemLabel: ['route', 'routes'] })).toBe('No routes');
    expect(formatFilterStatus({ count: 0, itemLabel: ['route', 'routes'], emptyMessage: 'No audit events' })).toBe(
      'No audit events'
    );
  });

  it('formats singular and plural matching counts', () => {
    expect(formatFilterStatus({ count: 1 })).toBe('1 matching result');
    expect(formatFilterStatus({ count: 3 })).toBe('3 matching results');
    expect(formatFilterStatus({ count: 1, itemLabel: ['provider', 'providers'] })).toBe('1 matching provider');
    expect(formatFilterStatus({ count: 4, itemLabel: ['provider', 'providers'] })).toBe('4 matching providers');
  });

  it('formats restored counts when filtering is cleared', () => {
    expect(formatFilterStatus({ count: 1, filtering: false, itemLabel: ['plugin', 'plugins'] })).toBe('1 plugin');
    expect(formatFilterStatus({ count: 7, filtering: false, itemLabel: ['plugin', 'plugins'] })).toBe('7 plugins');
  });

  it('appends page scope when paginated', () => {
    expect(formatFilterStatus({ count: 1, itemLabel: ['route', 'routes'], paginated: true })).toBe(
      '1 matching route on this page'
    );
    expect(formatFilterStatus({ count: 10, itemLabel: ['route', 'routes'], paginated: true })).toBe(
      '10 matching routes on this page'
    );
    expect(
      formatFilterStatus({ count: 25, filtering: false, itemLabel: ['audit event', 'audit events'], paginated: true })
    ).toBe('25 audit events on this page');
  });
});
