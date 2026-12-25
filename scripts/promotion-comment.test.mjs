import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import test from 'node:test';
import { pathToFileURL } from 'node:url';
import { isMainModule, promotionComment, promotionReview } from './promotion-comment.mjs';

const scriptPath = resolve(import.meta.dirname, 'promotion-comment.mjs');
const otherScriptPath = resolve(import.meta.dirname, 'verify-promotion-review.mjs');

function makeSavedPlan(overrides = {}) {
  return {
    version: 1,
    destination: 'https://olp.example.com',
    destination_digest: 'sha256:dest',
    external_bindings_digest: 'sha256:bindings',
    extra_ignored_field: 'ignored',
    plan: {
      digest: 'sha256:plan',
      actions: [{ kind: 'update', target: 'route/default' }],
      conflicts: [],
      blockers: []
    },
    ...overrides
  };
}

test('promotionReview normalizes valid plans and rejects incomplete ones', () => {
  const saved = makeSavedPlan();
  assert.deepEqual(promotionReview(saved), {
    version: 1,
    destination: 'https://olp.example.com',
    destination_digest: 'sha256:dest',
    external_bindings_digest: 'sha256:bindings',
    plan: {
      digest: 'sha256:plan',
      actions: [{ kind: 'update', target: 'route/default' }],
      conflicts: [],
      blockers: []
    }
  });

  assert.deepEqual(promotionReview(null), { error: 'planning_failed' });
  assert.deepEqual(promotionReview(makeSavedPlan({ version: 2 })), { error: 'planning_failed' });
  assert.deepEqual(promotionReview(makeSavedPlan({ destination: '' })), {
    error: 'planning_failed'
  });
  assert.deepEqual(
    promotionReview(makeSavedPlan({ plan: { digest: 'sha256:plan', actions: [], conflicts: [] } })),
    { error: 'planning_failed' }
  );
});

test('promotionComment escapes HTML, truncates long plans, and handles missing plans', () => {
  const comment = promotionComment(
    makeSavedPlan({
      plan: {
        digest: 'sha256:plan',
        actions: [{ note: '<script>&@team</script>' }],
        conflicts: [],
        blockers: []
      }
    })
  );
  assert.match(comment, /^OLP configuration plan\n\n<pre>[\s\S]+<\/pre>$/);
  assert.ok(comment.includes('&lt;script&gt;&amp;&#64;team&lt;/script&gt;'));

  const longComment = promotionComment(
    makeSavedPlan({
      plan: {
        digest: 'sha256:plan',
        actions: [{ payload: 'x'.repeat(50000) }],
        conflicts: [],
        blockers: []
      }
    })
  );
  assert.ok(
    longComment.endsWith(
      '\n\nComment truncated. Download the complete OLP plan review artifact.'
    )
  );

  assert.equal(
    promotionComment(null),
    'OLP configuration planning failed before a reviewable plan was produced. Check the workflow logs for its content-free error.'
  );
});

test('isMainModule checks import.meta.main first and falls back to resolved argv[1]', () => {
  const scriptURL = pathToFileURL(scriptPath).href;
  assert.equal(isMainModule({ main: true, url: scriptURL }, otherScriptPath), true);
  assert.equal(isMainModule({ main: false, url: scriptURL }, scriptPath), false);

  assert.equal(isMainModule({ main: undefined, url: scriptURL }, scriptPath), true);
  assert.equal(isMainModule({ main: undefined, url: scriptURL }, otherScriptPath), false);
  assert.equal(isMainModule({ main: undefined, url: scriptURL }, undefined), false);
  assert.equal(
    isMainModule({ main: undefined, url: scriptURL }, join(tmpdir(), 'nonexistent-olp-script.mjs')),
    false
  );

  const dir = mkdtempSync(join(tmpdir(), 'olp-promotion-comment-symlink-'));
  try {
    const linkPath = join(dir, 'promotion-comment-link.mjs');
    symlinkSync(scriptPath, linkPath);
    assert.equal(isMainModule({ main: undefined, url: scriptURL }, linkPath), true);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('CLI execution writes comment and review files directly and via symlink', () => {
  const dir = mkdtempSync(join(tmpdir(), 'olp-promotion-comment-cli-'));
  try {
    const planPath = join(dir, 'plan.json');
    const commentPath = join(dir, 'comment.json');
    const reviewPath = join(dir, 'review.json');
    const saved = makeSavedPlan();
    writeFileSync(planPath, JSON.stringify(saved));

    execFileSync(process.execPath, [scriptPath, planPath, commentPath, reviewPath]);
    assert.deepEqual(JSON.parse(readFileSync(commentPath, 'utf8')), {
      body: promotionComment(saved)
    });
    assert.deepEqual(JSON.parse(readFileSync(reviewPath, 'utf8')), promotionReview(saved));

    const linkPath = join(dir, 'promotion-comment-link.mjs');
    const linkCommentPath = join(dir, 'link-comment.json');
    const linkReviewPath = join(dir, 'link-review.json');
    symlinkSync(scriptPath, linkPath);
    execFileSync(process.execPath, [linkPath, join(dir, 'missing-plan.json'), linkCommentPath, linkReviewPath]);
    assert.deepEqual(JSON.parse(readFileSync(linkCommentPath, 'utf8')), {
      body: promotionComment(null)
    });
    assert.deepEqual(JSON.parse(readFileSync(linkReviewPath, 'utf8')), {
      error: 'planning_failed'
    });
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('importing promotion-comment.mjs as a module skips CLI execution', () => {
  const result = spawnSync(
    process.execPath,
    ['--input-type=module', '-e', `await import(${JSON.stringify(pathToFileURL(scriptPath).href)});`],
    { encoding: 'utf8' }
  );
  assert.equal(result.status, 0, result.stderr);
  assert.equal(result.stderr, '');
});
