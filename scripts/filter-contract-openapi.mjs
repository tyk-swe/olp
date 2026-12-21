import { readFileSync, writeFileSync } from 'node:fs';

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
// This reviewed list is independent of Go import aliases, tests and comments.
const roots = JSON.parse(readFileSync('internal/access/contract/roots.json', 'utf8'));
const keep = new Set(roots);
for (const name of roots) {
  if (!Object.hasOwn(schemas, name)) throw new Error(`Unknown management schema root: ${name}`);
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
