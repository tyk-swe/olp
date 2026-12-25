import { realpathSync } from 'node:fs';
import { readFile, writeFile } from 'node:fs/promises';
import { pathToFileURL } from 'node:url';

export function isMainModule(meta, argv1 = process.argv[1]) {
  if (typeof meta.main === 'boolean') return meta.main;
  if (!argv1) return false;
  try {
    return meta.url === pathToFileURL(realpathSync(argv1)).href;
  } catch {
    return false;
  }
}

export function promotionReview(saved) {
  const plan = saved?.plan;
  if (
    saved?.version !== 1 ||
    typeof saved.destination !== 'string' ||
    !saved.destination ||
    typeof saved.destination_digest !== 'string' ||
    !saved.destination_digest ||
    typeof saved.external_bindings_digest !== 'string' ||
    !saved.external_bindings_digest ||
    typeof plan?.digest !== 'string' ||
    !plan.digest ||
    !Array.isArray(plan.actions) ||
    !Array.isArray(plan.conflicts) ||
    !Array.isArray(plan.blockers)
  )
    return { error: 'planning_failed' };
  return {
    version: 1,
    destination: saved.destination,
    destination_digest: saved.destination_digest,
    external_bindings_digest: saved.external_bindings_digest,
    plan: {
      digest: plan.digest,
      actions: plan.actions,
      conflicts: plan.conflicts,
      blockers: plan.blockers
    }
  };
}

export function promotionComment(saved) {
  const plan = saved?.plan;
  if (
    !plan ||
    !Array.isArray(plan.actions) ||
    !Array.isArray(plan.conflicts) ||
    !Array.isArray(plan.blockers)
  )
    return 'OLP configuration planning failed before a reviewable plan was produced. Check the workflow logs for its content-free error.';
  const safe = JSON.stringify(
    {
      actions: plan.actions,
      conflicts: plan.conflicts,
      blockers: plan.blockers
    },
    null,
    2
  )
    .replaceAll('&', '&amp;')
    .replaceAll('<', '&lt;')
    .replaceAll('>', '&gt;')
    .replaceAll('@', '&#64;');
  const clipped = safe.length > 48000;
  return `OLP configuration plan\n\n<pre>${safe.slice(0, 48000)}</pre>${clipped ? '\n\nComment truncated. Download the complete OLP plan review artifact.' : ''}`;
}

if (isMainModule(import.meta)) {
  let saved;
  try {
    saved = JSON.parse(await readFile(process.argv[2], 'utf8'));
  } catch {
    saved = null;
  }
  await writeFile(
    process.argv[3],
    JSON.stringify({ body: promotionComment(saved) }),
    { mode: 0o600 }
  );
  await writeFile(
    process.argv[4],
    JSON.stringify(promotionReview(saved), null, 2),
    { mode: 0o600 }
  );
}
