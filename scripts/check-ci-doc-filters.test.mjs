import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync, statSync } from 'node:fs';
import { join, posix, resolve } from 'node:path';
import test from 'node:test';

const repoRoot = resolve(import.meta.dirname, '..');
const ciWorkflowPath = join(repoRoot, '.github/workflows/ci.yml');
const skippedDirs = new Set(['.git', '.local', '.svelte-kit', 'build', 'dist', 'node_modules']);

function parseChangesFilters(workflowText) {
  const lines = workflowText.split(/\r?\n/);
  const filtersLineIndex = lines.findIndex((line) => /^\s+filters:\s*\|$/.test(line));
  assert.ok(filtersLineIndex >= 0, 'Expected a `filters: |` block in .github/workflows/ci.yml');

  const blockIndent = lines[filtersLineIndex].match(/^(\s*)/)[1].length;
  const filters = new Map();
  let currentFilter = null;

  for (let i = filtersLineIndex + 1; i < lines.length; i++) {
    const line = lines[i];
    if (line.trim() === '') continue;
    const indent = line.match(/^(\s*)/)[1].length;
    if (indent <= blockIndent) break;

    const filterMatch = line.match(/^\s+([A-Za-z0-9_-]+):\s*$/);
    if (filterMatch) {
      currentFilter = filterMatch[1];
      filters.set(currentFilter, []);
      continue;
    }

    const itemMatch = line.match(/^\s+-\s+(.+?)\s*$/);
    if (itemMatch && currentFilter) {
      const pattern = itemMatch[1].replace(/^['"]|['"]$/g, '');
      filters.get(currentFilter).push(pattern);
    }
  }

  return filters;
}

function parseTestUnitGoFilterNames(workflowText) {
  const lines = workflowText.split(/\r?\n/);
  const jobStart = lines.findIndex((line) => line === '  test-unit-go:');
  assert.ok(jobStart >= 0, 'Expected a `test-unit-go` job in .github/workflows/ci.yml');

  let condition = null;
  for (let i = jobStart + 1; i < lines.length; i++) {
    const line = lines[i];
    if (/^ {2}[A-Za-z0-9_-]+:\s*$/.test(line)) break;
    const ifMatch = line.match(/^ {4}if:\s*(.+)$/);
    if (ifMatch) {
      condition = ifMatch[1];
      break;
    }
  }
  assert.ok(condition, 'Expected an `if:` condition on `test-unit-go` in .github/workflows/ci.yml');

  const names = [];
  for (const match of condition.matchAll(/needs\.changes\.outputs\.([A-Za-z0-9_-]+)\s*==\s*'true'/g)) {
    names.push(match[1]);
  }
  assert.ok(names.length > 0, 'Expected `test-unit-go` condition to reference `needs.changes.outputs.*`');
  return names;
}

function globToRegExp(glob) {
  let regex = '^';
  for (let i = 0; i < glob.length; i++) {
    if (glob[i] === '*' && glob[i + 1] === '*') {
      if (glob[i + 2] === '/') {
        regex += '(?:.*/)?';
        i += 2;
      } else {
        regex += '.*';
        i += 1;
      }
    } else if (glob[i] === '*') {
      regex += '[^/]*';
    } else {
      regex += glob[i].replace(/[.+^${}()|[\]\\]/g, '\\$&');
    }
  }
  regex += '$';
  return new RegExp(regex);
}

function filterMatchesPath(patterns, filePath) {
  let included = false;
  for (const rawPattern of patterns) {
    if (rawPattern.startsWith('!')) {
      if (globToRegExp(rawPattern.slice(1)).test(filePath)) return false;
    } else if (globToRegExp(rawPattern).test(filePath)) {
      included = true;
    }
  }
  return included;
}

function extractDocPathsFromGoTest(content) {
  const candidates = new Set();

  for (const match of content.matchAll(/(?:^|[^A-Za-z0-9_/-])(?:\.\.\/)*(docs\/[A-Za-z0-9._/-]+\.md)\b/g)) {
    candidates.add(posix.normalize(match[1]));
  }

  for (const match of content.matchAll(/"docs"((?:\s*,\s*"[^"\r\n]+")+)/g)) {
    const segments = Array.from(match[1].matchAll(/"([^"\r\n]+)"/g), (item) => item[1]);
    if (segments.length > 0 && segments.at(-1).endsWith('.md')) {
      candidates.add(posix.normalize(posix.join('docs', ...segments)));
    }
  }

  return candidates;
}

function collectGoTestFiles(dir, results = []) {
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    if (entry.isDirectory()) {
      if (!skippedDirs.has(entry.name)) {
        collectGoTestFiles(join(dir, entry.name), results);
      }
    } else if (entry.isFile() && entry.name.endsWith('_test.go')) {
      results.push(join(dir, entry.name));
    }
  }
  return results;
}

function collectReferencedExistingDocs(rootDir) {
  const references = new Map();
  for (const testFile of collectGoTestFiles(rootDir)) {
    const content = readFileSync(testFile, 'utf8');
    const relTestFile = testFile.slice(rootDir.length + 1).replaceAll('\\', '/');
    for (const docPath of extractDocPathsFromGoTest(content)) {
      if (!docPath.startsWith('docs/')) continue;
      const fullDocPath = join(rootDir, docPath);
      if (!existsSync(fullDocPath) || !statSync(fullDocPath).isFile()) continue;
      if (!references.has(docPath)) references.set(docPath, []);
      references.get(docPath).push(relTestFile);
    }
  }
  return references;
}

function findUncoveredDocPaths(workflowText, referencedDocs) {
  const filters = parseChangesFilters(workflowText);
  const goUnitFilterNames = parseTestUnitGoFilterNames(workflowText);
  const uncovered = [];

  for (const [docPath, testFiles] of Array.from(referencedDocs.entries()).sort(([a], [b]) => a.localeCompare(b))) {
    const matched = goUnitFilterNames.some((filterName) => {
      const patterns = filters.get(filterName);
      return Array.isArray(patterns) && filterMatchesPath(patterns, docPath);
    });
    if (!matched) {
      uncovered.push({ docPath, testFiles: testFiles.sort() });
    }
  }

  return uncovered;
}

test('every existing docs/**/*.md referenced in *_test.go triggers test-unit-go in ci.yml', () => {
  const workflowText = readFileSync(ciWorkflowPath, 'utf8');
  const referencedDocs = collectReferencedExistingDocs(repoRoot);

  assert.ok(referencedDocs.size > 0, 'Expected at least one docs/**/*.md path referenced by Go unit tests');
  assert.ok(referencedDocs.has('docs/use/caching.md'), 'Expected docs/use/caching.md to be detected');
  assert.ok(referencedDocs.has('docs/use/compatibility.md'), 'Expected docs/use/compatibility.md to be detected');

  const uncovered = findUncoveredDocPaths(workflowText, referencedDocs);
  assert.deepEqual(
    uncovered,
    [],
    `Docs tested by *_test.go are missing from test-unit-go path filters in .github/workflows/ci.yml:\n${uncovered
      .map(({ docPath, testFiles }) => `  - ${docPath} (referenced by ${testFiles.join(', ')})`)
      .join('\n')}`
  );
});

test('removing a tested doc path from ci.yml is caught as filter drift', () => {
  const workflowText = readFileSync(ciWorkflowPath, 'utf8');
  const referencedDocs = collectReferencedExistingDocs(repoRoot);

  for (const docPath of ['docs/use/caching.md', 'docs/use/compatibility.md']) {
    const drifted = workflowText.replace(`              - '${docPath}'\n`, '');
    assert.notEqual(drifted, workflowText, `Expected ${docPath} to be present in .github/workflows/ci.yml`);
    const uncovered = findUncoveredDocPaths(drifted, referencedDocs);
    assert.equal(uncovered.length, 1);
    assert.equal(uncovered[0].docPath, docPath);
  }
});

test('synthetic non-existent URIs are ignored and filepath.Join doc references are extracted', () => {
  const sample = `
    uri := federatedResourceURI(serverID, "file:///docs/a.md")
    p1 := filepath.Join("..", "..", "docs", "use", "guardrails.md")
    p2 := os.ReadFile("../../../docs/use/compatibility.md")
  `;
  const extracted = extractDocPathsFromGoTest(sample);
  assert.ok(extracted.has('docs/use/guardrails.md'));
  assert.ok(extracted.has('docs/use/compatibility.md'));
  assert.ok(!existsSync(join(repoRoot, 'docs/a.md')));
});

test('code filter exclusions prevent markdown docs from falsely counting as covered', () => {
  const workflowText = readFileSync(ciWorkflowPath, 'utf8');
  const filters = parseChangesFilters(workflowText);
  const codePatterns = filters.get('code');
  assert.ok(Array.isArray(codePatterns));
  assert.equal(filterMatchesPath(codePatterns, 'docs/use/caching.md'), false);
  assert.equal(filterMatchesPath(codePatterns, 'docs/use/compatibility.md'), false);
  assert.equal(filterMatchesPath(codePatterns, 'internal/observability/api_docs_test.go'), true);
});
