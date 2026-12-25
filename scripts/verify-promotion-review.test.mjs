import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { mkdtempSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import test from 'node:test';
import { pathToFileURL } from 'node:url';
import { promotionReview } from './promotion-comment.mjs';
import { verifyPromotionReview } from './verify-promotion-review.mjs';

const scriptPath = resolve(import.meta.dirname, 'verify-promotion-review.mjs');

function makeSavedPlan(overrides = {}) {
  return {
    version: 1,
    destination: 'https://olp.example.com',
    destination_digest: 'sha256:dest',
    external_bindings_digest: 'sha256:bindings',
    plan: {
      digest: 'sha256:plan',
      actions: [{ kind: 'create', target: 'route/default' }],
      conflicts: [],
      blockers: []
    },
    ...overrides
  };
}

test('verifyPromotionReview accepts matching clean plans and rejects mismatches or blockers', () => {
  const saved = makeSavedPlan();
  const reviewed = promotionReview(saved);
  assert.doesNotThrow(() => verifyPromotionReview(saved, reviewed));

  const drifted = makeSavedPlan({
    plan: { ...saved.plan, digest: 'sha256:different' }
  });
  assert.throws(() => verifyPromotionReview(drifted, reviewed), /differs from the committed review/);

  const withConflict = makeSavedPlan({
    plan: { ...saved.plan, conflicts: [{ target: 'route/default' }] }
  });
  assert.throws(
    () => verifyPromotionReview(withConflict, promotionReview(withConflict)),
    /differs from the committed review/
  );

  const withBlocker = makeSavedPlan({
    plan: { ...saved.plan, blockers: [{ reason: 'missing secret' }] }
  });
  assert.throws(
    () => verifyPromotionReview(withBlocker, promotionReview(withBlocker)),
    /differs from the committed review/
  );

  assert.throws(
    () => verifyPromotionReview(null, { error: 'planning_failed' }),
    /differs from the committed review/
  );
});

test('CLI execution verifies reviews directly and via symlink, and fails on mismatch', () => {
  const dir = mkdtempSync(join(tmpdir(), 'olp-verify-promotion-cli-'));
  try {
    const planPath = join(dir, 'plan.json');
    const reviewPath = join(dir, 'review.json');
    const mismatchedReviewPath = join(dir, 'mismatched-review.json');
    const saved = makeSavedPlan();
    const reviewed = promotionReview(saved);
    writeFileSync(planPath, JSON.stringify(saved));
    writeFileSync(reviewPath, JSON.stringify(reviewed));
    writeFileSync(
      mismatchedReviewPath,
      JSON.stringify({ ...reviewed, destination_digest: 'sha256:stale' })
    );

    const ok = spawnSync(process.execPath, [scriptPath, planPath, reviewPath], {
      encoding: 'utf8'
    });
    assert.equal(ok.status, 0, ok.stderr);
    assert.equal(ok.stderr, '');

    const linkPath = join(dir, 'verify-promotion-review-link.mjs');
    symlinkSync(scriptPath, linkPath);
    const okViaSymlink = spawnSync(process.execPath, [linkPath, planPath, reviewPath], {
      encoding: 'utf8'
    });
    assert.equal(okViaSymlink.status, 0, okViaSymlink.stderr);

    const mismatch = spawnSync(process.execPath, [scriptPath, planPath, mismatchedReviewPath], {
      encoding: 'utf8'
    });
    assert.equal(mismatch.status, 1);
    assert.match(
      mismatch.stderr,
      /The current plan must match a valid committed review before applying\./
    );

    const missing = spawnSync(
      process.execPath,
      [scriptPath, join(dir, 'missing.json'), reviewPath],
      { encoding: 'utf8' }
    );
    assert.equal(missing.status, 1);
    assert.match(
      missing.stderr,
      /The current plan must match a valid committed review before applying\./
    );
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('importing verify-promotion-review.mjs as a module skips CLI execution', () => {
  const result = spawnSync(
    process.execPath,
    ['--input-type=module', '-e', `await import(${JSON.stringify(pathToFileURL(scriptPath).href)});`],
    { encoding: 'utf8' }
  );
  assert.equal(result.status, 0, result.stderr);
  assert.equal(result.stderr, '');
});
