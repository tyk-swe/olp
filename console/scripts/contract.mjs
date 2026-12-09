import { readFile } from 'node:fs/promises';
import { join, resolve } from 'node:path';

export const consoleRoot = resolve(import.meta.dirname, '..');
export const contract = JSON.parse(await readFile(join(consoleRoot, '../management/management.json'), 'utf8'));

export function generatedHeader(script) {
  return `// Generated from management/management.json by console/scripts/${script}.
// Regenerate with \`make api\`; never edit this file.
`;
}
