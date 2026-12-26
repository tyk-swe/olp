import { describe, expect, it } from 'vitest';
import type { Grant } from '#lib/session/authorization.js';
import { setupProgress } from './setupProgress.js';

const operatorGrant: Grant = { operations: ['read', 'configure', 'keys', 'playground'], access_scope: 'global' };

const viewerGrant: Grant = { operations: ['read'], access_scope: 'global' };

describe('setupProgress', () => {
  it('tracks four setup steps and keeps setup incomplete after route activation without a key', () => {
    const progress = setupProgress(
      { active_providers: 1, enabled_models: 3, active_routes: 1, usable_api_key: false },
      operatorGrant
    );

    expect(progress.complete).toBe(false);
    expect(progress.completeCount).toBe(2);
    expect(progress.steps).toHaveLength(4);
    expect(progress.steps[2]).toMatchObject({
      label: 'Create an API key',
      href: 'keys/new',
      current: true,
      complete: false
    });
    expect(progress.steps[3]).toMatchObject({
      label: 'Send a test request',
      href: 'playground',
      current: false,
      complete: false
    });
    expect(progress.nextStep?.label).toBe('Create an API key');
  });

  it('requires provider, route, usable API key, and a verified request for 4 of 4 complete', () => {
    const beforeTest = setupProgress(
      { active_providers: 1, enabled_models: 1, active_routes: 1, usable_api_key: true },
      operatorGrant,
      { verifiedRequest: false }
    );
    expect(beforeTest.complete).toBe(false);
    expect(beforeTest.completeCount).toBe(3);
    expect(beforeTest.nextStep).toMatchObject({ label: 'Send a test request', href: 'playground' });

    const verifiedOnly = setupProgress(
      { active_providers: 1, enabled_models: 1, active_routes: 1, usable_api_key: false },
      operatorGrant,
      { verifiedRequest: true }
    );
    expect(verifiedOnly.complete).toBe(false);
    expect(verifiedOnly.completeCount).toBe(3);

    const allDone = setupProgress(
      { active_providers: 1, enabled_models: 1, active_routes: 1, usable_api_key: true },
      operatorGrant,
      { verifiedRequest: true }
    );
    expect(allDone.complete).toBe(true);
    expect(allDone.completeCount).toBe(4);
    expect(allDone.nextStep).toBeUndefined();
  });

  it('surfaces permission notes for read-only viewers on restricted steps', () => {
    const progress = setupProgress(
      { active_providers: 1, enabled_models: 1, active_routes: 1, usable_api_key: true },
      viewerGrant,
      { verifiedRequest: false }
    );

    expect(progress.complete).toBe(false);
    expect(progress.nextStep).toBeUndefined();
    expect(progress.steps[3]).toMatchObject({
      label: 'Send a test request',
      allowed: false,
      current: true,
      permissionNote: 'Ask an owner or operator to finish setup.'
    });
    expect(progress.canImportLiteLLM).toBe(false);
    expect(progress.canImportPortkey).toBe(false);
  });

  it('enables LiteLLM and Portkey import entry points only when the grant allows configuration import', () => {
    const emptyOverview = { active_providers: 0, enabled_models: 0, active_routes: 0, usable_api_key: false };
    expect(setupProgress(emptyOverview, operatorGrant).canImportLiteLLM).toBe(true);
    expect(setupProgress(emptyOverview, operatorGrant).canImportPortkey).toBe(true);
    expect(setupProgress(emptyOverview, viewerGrant).canImportLiteLLM).toBe(false);
    expect(setupProgress(emptyOverview, viewerGrant).canImportPortkey).toBe(false);
  });
});
