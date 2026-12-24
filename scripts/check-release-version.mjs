import { readFileSync } from 'node:fs';
import { join, resolve } from 'node:path';

const repoRoot = resolve(import.meta.dirname, '..');
const json = (text) => JSON.parse(text);

export const versionCopies = [
  ['console/package.json', (text) => json(text).version],
  ['deploy/helm/Chart.yaml', (text) => /^version:\s*["']?([^"'\s]+)/m.exec(text)?.[1]],
  ['deploy/helm/Chart.yaml', (text) => /^appVersion:\s*["']?([^"'\s]+)/m.exec(text)?.[1]],
  ['deploy/helm/Chart.yaml', (text) => /image: ghcr\.io\/tyk-swe\/olp:(\S+)/.exec(text)?.[1]],
  ['deploy/Dockerfile', (text) => /^ARG OLP_VERSION=(.+)$/m.exec(text)?.[1]],
  ['deploy/Dockerfile.runner', (text) => /^ARG OLP_VERSION=(.+)$/m.exec(text)?.[1]],
  ['deploy/compose.yaml', (text) => /ghcr\.io\/tyk-swe\/olp:([^}\s]+)/.exec(text)?.[1]],
  [
    'deploy/compose.yaml',
    (text) => Array.from(text.matchAll(/ghcr\.io\/tyk-swe\/olp-runner:([^}\s]+)/g), (match) => match[1])
  ],
  ['docs/operate/deployment.md', (text) => /^VERSION=(\S+)$/m.exec(text)?.[1]],
  ['management/openapi/document.json', (text) => json(text).info?.version],
  ['management/management.json', (text) => json(text).info?.version]
];

export function checkReleaseVersion(read, tag) {
  const version = json(read('package.json')).version;
  if (!/^0\.\d+\.\d+$/.test(version ?? '')) throw new Error('Expected a 0.x.y workspace version');
  for (const [file, extract] of versionCopies) {
    const extracted = extract(read(file));
    const actuals = Array.isArray(extracted) ? extracted : [extracted];
    if (actuals.length === 0)
      throw new Error(`${file} has no matching version; expected workspace ${version}`);
    for (const actual of actuals) {
      if (actual !== version)
        throw new Error(`${file} version ${actual} does not match workspace ${version}`);
    }
  }
  if (tag && tag !== `v${version}`) throw new Error(`Tag must equal v${version}`);
  return version;
}

if (import.meta.main) {
  const version = checkReleaseVersion(
    (file) => readFileSync(join(repoRoot, file), 'utf8'),
    process.argv[2]
  );
  console.log(`Release version: ${version}`);
}
