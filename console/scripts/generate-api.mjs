import { spawn } from 'node:child_process';
import { createHash } from 'node:crypto';
import { mkdir, readFile, writeFile } from 'node:fs/promises';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const consoleRoot = join(dirname(fileURLToPath(import.meta.url)), '..');
const stampFile = join(consoleRoot, 'node_modules/.cache/olp-api-generate.json');

const inputFiles = [
  join(consoleRoot, '../management/management.json'),
  join(consoleRoot, 'package.json'),
  join(consoleRoot, 'scripts/contract.mjs'),
  join(consoleRoot, 'scripts/generate-api.mjs'),
  join(consoleRoot, 'scripts/generate-enums.mjs'),
  join(consoleRoot, 'scripts/generate-requirements.mjs')
];

const outputFiles = [
  join(consoleRoot, 'src/lib/management/schema.d.ts'),
  join(consoleRoot, 'src/lib/management/requirements.ts'),
  join(consoleRoot, 'src/lib/management/enums.ts')
];

async function digestFiles(paths) {
  const hash = createHash('sha256');
  const contents = await Promise.all(paths.map((path) => readFile(path)));
  for (let index = 0; index < paths.length; index++) {
    hash.update(paths[index]);
    hash.update('\0');
    hash.update(contents[index]);
    hash.update('\0');
  }
  return hash.digest('hex');
}

async function isUpToDate(inputsDigest) {
  try {
    const [stampRaw, outputsDigest] = await Promise.all([readFile(stampFile, 'utf8'), digestFiles(outputFiles)]);
    const stamp = JSON.parse(stampRaw);
    return stamp.inputs === inputsDigest && stamp.outputs === outputsDigest;
  } catch {
    return false;
  }
}

function runCommand(command, args) {
  return new Promise((resolve, reject) => {
    const child = spawn(command, args, { cwd: consoleRoot, stdio: 'inherit' });
    child.on('error', reject);
    child.on('exit', (code, signal) => {
      if (code === 0) {
        resolve();
        return;
      }
      reject(new Error(`${command} ${args.join(' ')} exited with ${signal ?? code}`));
    });
  });
}

const inputsDigest = await digestFiles(inputFiles);
if (!(await isUpToDate(inputsDigest))) {
  const openapiBin = join(consoleRoot, 'node_modules/.bin/openapi-typescript');
  await Promise.all([
    runCommand(openapiBin, ['../management/management.json', '-o', 'src/lib/management/schema.d.ts']),
    runCommand(process.execPath, ['scripts/generate-requirements.mjs']),
    runCommand(process.execPath, ['scripts/generate-enums.mjs'])
  ]);
  const outputsDigest = await digestFiles(outputFiles);
  await mkdir(dirname(stampFile), { recursive: true });
  await writeFile(stampFile, `${JSON.stringify({ inputs: inputsDigest, outputs: outputsDigest })}\n`);
}
