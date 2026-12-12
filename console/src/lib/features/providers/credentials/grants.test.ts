import { describe, expect, it } from 'vitest';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { importSubscriptionCredentials, startGrantEnrollment } from './grants.js';
import {
  grantCompletion,
  grantEnrollment,
  provider as providerFixture
} from '#lib/features/providers/test/fixtures.js';

const provider = providerFixture();
const enrollment = grantEnrollment({ provider_id: provider.id });
const completion = grantCompletion({ provider_id: provider.id });

describe('provider grant API', () => {
  it.each([
    ['codex-subscription', 'codex-import'],
    ['claude-subscription', 'claude-import'],
    ['antigravity-subscription', 'antigravity-import']
  ] as const)('imports %s through its authorized endpoint', async (profile, path) => {
    const credentials = '{"fixture":"not-a-real-secret"}';
    serve(
      routes({
        [`POST /api/v1/providers/${provider.id}/${path}`]: async (request) => {
          expect(request.headers.get('If-Match')).toBe(`"${provider.etag}"`);
          expect(await request.json()).toEqual({ credentials });
          return json(completion, 201);
        }
      })
    );
    expect(await importSubscriptionCredentials(provider, credentials, profile)).toEqual(completion);
  });

  it.each([undefined, enrollment.slot_id])('starts enrollment for slot %s', async (slotId) => {
    serve(
      routes({
        [`POST /api/v1/providers/${provider.id}/grant-enrollments`]: async (request) => {
          expect(request.headers.get('If-Match')).toBe(`"${provider.etag}"`);
          if (slotId) expect(await request.json()).toEqual({ slot_id: slotId });
          else expect(await request.text()).toBe('');
          return json(enrollment, 201);
        }
      })
    );
    expect(await startGrantEnrollment(provider, slotId)).toEqual(enrollment);
  });
});
