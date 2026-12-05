import { describe, expect, it } from 'vitest';
import { json, route, serve } from '#lib/session/test/transport.js';
import { ApiProblem } from '#lib/management/http.js';
import { listPublications } from '#lib/domain/publications/api.js';
import * as api from './publicationApi';

const id = '0192cf87-d4ab-7f2e-a8b1-c2d3e4f50607';
const publication: api.Publication = {
  id,
  project_id: 'project-a',
  name: 'Tools',
  kind: 'toolset',
  etag: 'before',
  revision_id: 'revision-a',
  retired: false,
  draft: { project_id: 'project-a', name: 'Tools', toolset: { tools: [] } }
};

describe('publication HTTP contracts', () => {
  it.each(['toolsets', 'agents', 'prompts'] as const)(
    'reads every %s page and the selected revision',
    async (kind) => {
      serve((request) => {
        const url = new URL(request.url);
        if (url.pathname.endsWith('/revisions/revision-b')) {
          route(request, 'GET', `/api/v1/${kind}/${id}/revisions/revision-b`);
          return json({ revision_id: 'revision-b' });
        }
        if (url.pathname.endsWith(id)) {
          route(request, 'GET', `/api/v1/${kind}/${id}`);
          return json(publication);
        }
        route(request, 'GET', `/api/v1/${kind}`);
        expect(url.searchParams.get('limit')).toBe('200');
        const cursor = url.searchParams.get('cursor');
        expect([null, 'next-page']).toContain(cursor);
        return cursor === null
          ? json({ items: [publication], next_cursor: 'next-page' })
          : json({
              items: [{ ...publication, id: 'second' }],
              next_cursor: null
            });
      });
      expect((await listPublications(kind)).map((item) => item.id)).toEqual([
        id,
        'second'
      ]);
      expect(await api.getPublication(kind, id)).toEqual(publication);
      expect(await api.getRevision(kind, id, 'revision-b')).toEqual({
        revision_id: 'revision-b'
      });
    }
  );

  it.each(['toolsets', 'agents', 'prompts'] as const)(
    'creates, updates, publishes and retires %s with the correct write identity',
    async (kind) => {
      const input: api.Draft = { project_id: 'project-a', name: 'Changed' };
      serve(async (request) => {
        const path = new URL(request.url).pathname;
        expect(request.headers.get('Idempotency-Key')).toBe('write-identity');
        if (request.method === 'POST' && path === `/api/v1/${kind}`) {
          route(request, 'POST', path);
          expect(request.headers.has('If-Match')).toBe(false);
          expect(await request.json()).toEqual(input);
          return json(publication, 201);
        }
        expect(request.headers.get('If-Match')).toBe('"before"');
        if (path.endsWith('/publish')) {
          route(request, 'POST', `/api/v1/${kind}/${id}/publish`);
          return json({ ...publication, revision_id: 'published' });
        }
        route(request, request.method, `/api/v1/${kind}/${id}`);
        if (request.method === 'PUT') {
          expect(await request.json()).toEqual(input);
          return json({ ...publication, name: input.name });
        }
        expect(request.method).toBe('DELETE');
        return new Response(null, { status: 204 });
      });
      expect(
        await api.savePublication(kind, null, input, 'write-identity')
      ).toEqual(publication);
      expect(
        (await api.savePublication(kind, publication, input, 'write-identity'))
          .name
      ).toBe('Changed');
      expect(
        (await api.publish(kind, publication, 'write-identity')).revision_id
      ).toBe('published');
      await expect(
        api.retire(kind, publication, 'write-identity')
      ).resolves.toBeUndefined();
    }
  );

  it('updates the selected prompt label and preserves write refusals', async () => {
    serve(async (request) => {
      route(request, 'PUT', `/api/v1/prompts/${id}/labels/staging`);
      expect(request.headers.get('If-Match')).toBe('"before"');
      expect(request.headers.get('Idempotency-Key')).toBe('label-write');
      expect(await request.json()).toEqual({ revision_id: 'pinned' });
      return json(publication);
    });
    expect(
      await api.setLabel(publication, 'staging', 'pinned', 'label-write')
    ).toEqual(publication);
    serve(() =>
      json(
        {
          title: 'Changed elsewhere',
          detail: 'Refresh before changing this resource',
          status: 412
        },
        412
      )
    );
    await expect(
      api.setLabel(publication, 'production', 'pinned', 'label-write')
    ).rejects.toMatchObject({
      problem: { status: 412 },
      message: 'Refresh before changing this resource'
    });
    await expect(
      api.retire('prompts', publication, 'retire-write')
    ).rejects.toBeInstanceOf(ApiProblem);
  });
});

it('returns publication receipts after the captured command commits', async () => {
  const observed = { id, etag: publication.etag };
  const input = { ...publication.draft, name: 'Saved command' };
  const committed = { ...publication, name: input.name, etag: 'committed' };
  serve(async (request) => {
    route(request, 'PUT', `/api/v1/toolsets/${id}`);
    expect(request.headers.get('If-Match')).toBe('"before"');
    expect(request.headers.get('Idempotency-Key')).toBe('command-write');
    expect(await request.json()).toEqual(input);
    return json(committed);
  });
  const receipt = await api.executePublication(
    { action: 'update', kind: 'toolsets', observed, input },
    'command-write'
  );
  expect(receipt).toMatchObject({ kind: 'updated', publication: committed });
  serve((request) => {
    route(request, 'DELETE', `/api/v1/toolsets/${id}`);
    expect(request.headers.get('If-Match')).toBe('"committed"');
    return new Response(null, { status: 204 });
  });
  expect(
    await api.executePublication(
      {
        action: 'retire',
        kind: 'toolsets',
        observed: { id, etag: committed.etag }
      },
      'retirement-write'
    )
  ).toMatchObject({ kind: 'retired', id });
});
