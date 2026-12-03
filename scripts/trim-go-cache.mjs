import { readdir, rm, stat, writeFile } from 'node:fs/promises';
import path from 'node:path';
import { parseArgs } from 'node:util';

const hour = 60 * 60 * 1000;
// Go refreshes an entry's mtime on use only once it is an hour old, so a used entry can look an hour stale.
const mtimeLag = hour;
const mib = 1024 ** 2;
const gib = 1024 ** 3;
const usage =
  'usage: trim-go-cache.mjs --max-gib <n> <cache-dir> | --unused-since <unix-seconds> <cache-dir>...';

async function entrySize(file, info) {
  if (!info.isDirectory()) return info.size;
  const children = await readdir(file, { withFileTypes: true, recursive: true }).catch(() => []);
  const sizes = await Promise.all(
    children
      .filter((child) => child.isFile())
      .map((child) => stat(path.join(child.parentPath, child.name)).then((s) => s.size, () => 0))
  );
  return sizes.reduce((sum, size) => sum + size, 0);
}

async function readEntry(file) {
  const info = await stat(file).catch(() => undefined);
  return info && { file, used: info.mtimeMs, size: await entrySize(file, info) };
}

async function listEntries(dir) {
  const subdirs = await readdir(dir, { withFileTypes: true }).catch(() => []);
  const groups = await Promise.all(
    subdirs
      .filter((subdir) => subdir.isDirectory() && /^[0-9a-f]{2}$/.test(subdir.name))
      .map(async (subdir) => {
        const names = await readdir(path.join(dir, subdir.name)).catch(() => []);
        const entries = await Promise.all(
          names
            .filter((name) => name.endsWith('-a') || name.endsWith('-d'))
            .map((name) => readEntry(path.join(dir, subdir.name, name)))
        );
        return entries.filter(Boolean);
      })
  );
  return groups.flat().sort((a, b) => a.used - b.used);
}

async function removeIfUnused(entry, before) {
  const info = await stat(entry.file).catch(() => undefined);
  if (!info || info.mtimeMs >= before) return false;
  await rm(entry.file, { recursive: true, force: true });
  return true;
}

async function trim(dir, { limit, before }) {
  const entries = await listEntries(dir);
  const excess = entries.reduce((sum, entry) => sum + entry.size, 0) - limit;
  const eligible = entries.filter((entry) => entry.used < before);
  const { count } = eligible.reduce(
    (picked, entry) =>
      picked.bytes < excess
        ? { count: picked.count + 1, bytes: picked.bytes + entry.size }
        : picked,
    { count: 0, bytes: 0 }
  );
  const candidates = eligible.slice(0, count);
  const removed = await Promise.all(candidates.map((entry) => removeIfUnused(entry, before)));
  const gone = candidates.filter((_, index) => removed[index]);
  return { count: gone.length, bytes: gone.reduce((sum, entry) => sum + entry.size, 0) };
}

function report(dir, { count, bytes }) {
  console.log(`trimmed ${Math.round(bytes / mib)} MiB in ${count} entries from ${dir}`);
}

async function claimHourlyRun(dir, now) {
  const stamp = path.join(dir, 'olp-trim.txt');
  const sinceLast = await stat(stamp).then((s) => now - s.mtimeMs, () => Infinity);
  if (sinceLast >= 0 && sinceLast < hour) return false;
  await writeFile(stamp, `${Math.floor(now / 1000)}\n`);
  return true;
}

async function capCache(dir, limit, now) {
  const exists = await stat(dir).then((s) => s.isDirectory(), () => false);
  if (!exists || !(await claimHourlyRun(dir, now))) return;
  const removed = await trim(dir, { limit, before: now - 2 * hour - mtimeLag });
  if (removed.count > 0) report(dir, removed);
}

async function dropUnused(dirs, since) {
  const before = since - mtimeLag;
  const results = await Promise.all(dirs.map((dir) => trim(dir, { limit: 0, before })));
  results.forEach((removed, index) => report(dirs[index], removed));
}

function parse(args) {
  const { values, positionals } = parseArgs({
    args,
    allowPositionals: true,
    options: { 'max-gib': { type: 'string' }, 'unused-since': { type: 'string' } }
  });
  const maxGib = values['max-gib'];
  const since = values['unused-since'];
  const whole = (value) => /^\d+$/.test(value ?? '');
  if (whole(maxGib) && since === undefined && positionals.length === 1 && Number(maxGib) > 0) {
    return { kind: 'cap', dir: positionals[0], limit: Number(maxGib) * gib };
  }
  if (whole(since) && maxGib === undefined && positionals.length > 0) {
    return { kind: 'unused', dirs: positionals, since: Number(since) * 1000 };
  }
  return { kind: 'usage' };
}

const command = parse(process.argv.slice(2));
switch (command.kind) {
  case 'cap':
    await capCache(command.dir, command.limit, Date.now());
    break;
  case 'unused':
    await dropUnused(command.dirs, command.since);
    break;
  case 'usage':
    console.error(usage);
    process.exitCode = 2;
}
