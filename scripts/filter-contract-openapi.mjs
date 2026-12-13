import { readdirSync, readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

const importPattern = /(?:^|\s)(?:([A-Za-z_][A-Za-z0-9_]*)\s+)?"github\.com\/tyk-swe\/olp\/internal\/access\/contract"/m;
const scanRoots = ['cmd', 'internal', 'management', 'tests'];

function walkGoFiles(dir, out = []) {
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const full = join(dir, entry.name);
    if (entry.isDirectory()) {
      walkGoFiles(full, out);
    } else if (entry.name.endsWith('.go') && full !== join('internal', 'access', 'contract', 'types.gen.go')) {
      out.push(full);
    }
  }
  return out;
}

function collectReferencedSymbols() {
  const symbols = new Set();
  for (const root of scanRoots) {
    for (const file of walkGoFiles(root)) {
      const source = readFileSync(file, 'utf8');
      const match = importPattern.exec(source);
      if (!match) continue;
      const pkg = match[1] ?? 'contract';
      const refPattern = new RegExp(`\\b${pkg}\\.([A-Z][A-Za-z0-9_]*)\\b`, 'g');
      for (const ref of source.matchAll(refPattern)) {
        symbols.add(ref[1]);
      }
    }
  }
  return symbols;
}

function collectSchemaRefs(node, out) {
  if (!node || typeof node !== 'object') return;
  if (Array.isArray(node)) {
    for (const item of node) collectSchemaRefs(item, out);
    return;
  }
  if (typeof node.$ref === 'string' && node.$ref.startsWith('#/components/schemas/')) {
    out.add(node.$ref.slice('#/components/schemas/'.length));
  }
  for (const value of Object.values(node)) {
    collectSchemaRefs(value, out);
  }
}

const [inputPath, outputPath] = process.argv.slice(2);
const doc = JSON.parse(readFileSync(inputPath, 'utf8'));
const schemas = doc.components?.schemas ?? {};
const schemaNames = Object.keys(schemas).sort((a, b) => b.length - a.length);
const symbols = collectReferencedSymbols();

const keep = new Set();
for (const sym of symbols) {
  if (sym in schemas) {
    keep.add(sym);
    continue;
  }
  const prefix = schemaNames.find((name) => sym.startsWith(name));
  if (prefix) keep.add(prefix);
}

const queue = [...keep];
while (queue.length > 0) {
  const name = queue.pop();
  const refs = new Set();
  collectSchemaRefs(schemas[name], refs);
  for (const ref of refs) {
    if (ref in schemas && !keep.has(ref)) {
      keep.add(ref);
      queue.push(ref);
    }
  }
}

const prunedSchemas = Object.fromEntries(
  [...keep].sort().map((name) => [name, schemas[name]])
);

const pruned = {
  openapi: doc.openapi,
  info: doc.info,
  paths: {},
  components: { schemas: prunedSchemas }
};

writeFileSync(outputPath, `${JSON.stringify(pruned, null, 2)}\n`);
