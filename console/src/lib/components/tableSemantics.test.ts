import { readdirSync, readFileSync } from 'node:fs';
import { join, relative } from 'node:path';
import { expect, it } from 'vitest';

const srcRoot = join(process.cwd(), 'src');

function walk(dir: string, extensions: readonly string[]): string[] {
  const results: string[] = [];
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const full = join(dir, entry.name);
    if (entry.isDirectory()) results.push(...walk(full, extensions));
    else if (extensions.some((ext) => entry.name.endsWith(ext))) results.push(full);
  }
  return results;
}

it('gives every console table an accessible name and scope="col" on column headers', () => {
  const missingCaptions: string[] = [];
  const missingScopes: string[] = [];

  for (const file of walk(srcRoot, ['.svelte'])) {
    const content = readFileSync(file, 'utf8');
    const rel = relative(srcRoot, file);
    for (const match of content.matchAll(/<table\b[^>]*>([\s\S]*?)<\/table>/g)) {
      const tableHtml = match[0];
      const openTag = tableHtml.slice(0, tableHtml.indexOf('>') + 1);
      if (!/<caption\b/.test(tableHtml) && !/aria-label(ledby)?=/.test(openTag)) {
        missingCaptions.push(rel);
      }
      const thead = tableHtml.match(/<thead\b[^>]*>([\s\S]*?)<\/thead>/)?.[1] ?? '';
      for (const th of thead.matchAll(/<th\b[^>]*>/g)) {
        if (!/\bscope=["']col["']/.test(th[0])) {
          missingScopes.push(`${rel}: ${th[0]}`);
        }
      }
    }
  }

  expect(missingCaptions).toEqual([]);
  expect(missingScopes).toEqual([]);
});

it('does not override table element display values to grid or block in console stylesheets', () => {
  const violations: string[] = [];
  const files = walk(srcRoot, ['.css', '.svelte']);

  for (const file of files) {
    const content = readFileSync(file, 'utf8');
    const rel = relative(srcRoot, file);
    const cssBlocks = file.endsWith('.css')
      ? [content]
      : [...content.matchAll(/<style\b[^>]*>([\s\S]*?)<\/style>/g)].map((m) => m[1]);

    for (const css of cssBlocks) {
      if (/\bstacked-table\b/.test(css)) {
        violations.push(`${rel}: stacked-table`);
      }
      for (const rule of css.matchAll(/([^{}@]+)\{([^{}]+)\}/g)) {
        const selectors = rule[1].split(',').map((s) => s.trim());
        const body = rule[2];
        if (!/\bdisplay\s*:\s*(grid|block)\b/.test(body)) continue;
        for (const selector of selectors) {
          const subject = selector.split(/[\s>+~]+/).pop() ?? '';
          if (
            /^(?:table|tbody|tr|td|\.data-table)(?:$|[.:[)])/.test(subject) ||
            /:global\(\.(?:data-table)\)$/.test(subject)
          ) {
            violations.push(`${rel}: ${selector}`);
          }
        }
      }
    }
  }

  expect(violations).toEqual([]);
});
