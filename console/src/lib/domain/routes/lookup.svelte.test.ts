import { describe, expect, it, vi } from 'vitest';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { mountState } from '#test/mount.js';
import { routeKeys } from './api.js';
import { useRouteLookup } from './lookup.svelte.js';

const ROUTE_UUID = '123e4567-e89b-12d3-a456-426614174000';

describe('useRouteLookup', () => {
  it('trims a route slug and resolves it via GET /api/v1/routes when permitted', async () => {
    const listRoutes = vi.fn((request: Request) => {
      expect(new URL(request.url).searchParams.get('q')).toBe('support-chat');
      return json({ items: [{ id: ROUTE_UUID, slug: 'support-chat' }] });
    });
    serve(routes({ 'GET /api/v1/routes': listRoutes }), ['read']);

    const { value: query, client } = mountState(() => useRouteLookup(() => '  support-chat  '));

    await eventually(() => {
      expect(query.data?.id).toBe(ROUTE_UUID);
      expect(query.data?.slug).toBe('support-chat');
    });
    expect(listRoutes).toHaveBeenCalledTimes(1);
    expect(client.getQueryData(routeKeys.lookup('support-chat'))).toMatchObject({
      id: ROUTE_UUID,
      slug: 'support-chat'
    });
  });

  it('resolves a UUID route via GET /api/v1/routes/{route_id} when permitted', async () => {
    const getById = vi.fn(() => json({ id: ROUTE_UUID, slug: 'support-chat' }));
    serve(routes({ [`GET /api/v1/routes/${ROUTE_UUID}`]: getById }), ['read']);

    const { value: query } = mountState(() => useRouteLookup(() => ` ${ROUTE_UUID} `));

    await eventually(() => {
      expect(query.data?.slug).toBe('support-chat');
    });
    expect(getById).toHaveBeenCalledTimes(1);
  });

  it('disables the query when route is blank or the caller lacks route read permissions', () => {
    const fetchSpy = vi.fn(() => json({ items: [] }));
    serve(fetchSpy, ['usage']);

    const blank = mountState(() => useRouteLookup(() => '   '));
    const unauthorizedSlug = mountState(() => useRouteLookup(() => 'support-chat'));
    const unauthorizedUuid = mountState(() => useRouteLookup(() => ROUTE_UUID));

    expect(blank.value.isEnabled).toBe(false);
    expect(unauthorizedSlug.value.isEnabled).toBe(false);
    expect(unauthorizedUuid.value.isEnabled).toBe(false);
    expect(fetchSpy).not.toHaveBeenCalled();
  });

  it('shares a single cache entry across multiple consumers for the same route', async () => {
    const listRoutes = vi.fn(() => json({ items: [{ id: ROUTE_UUID, slug: 'support-chat' }] }));
    serve(routes({ 'GET /api/v1/routes': listRoutes }), ['read']);

    const { value: pair } = mountState(() => ({
      first: useRouteLookup(() => 'support-chat'),
      second: useRouteLookup(() => ' support-chat ')
    }));

    await eventually(() => {
      expect(pair.first.data?.slug).toBe('support-chat');
      expect(pair.second.data?.slug).toBe('support-chat');
    });
    expect(listRoutes).toHaveBeenCalledTimes(1);
  });
});
