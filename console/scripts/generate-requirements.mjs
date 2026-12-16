import { writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { consoleRoot, contract, generatedHeader } from './contract.mjs';

const methods = ['get', 'put', 'post', 'delete', 'patch'];
const routes = [];
for (const [path, item] of Object.entries(contract.paths)) {
  for (const method of methods) {
    const operation = item[method];
    if (!operation) continue;
    const security = operation.security;
    if (!Array.isArray(security)) throw new Error(`${method} ${path} declares no security requirement`);
    const isPublic = security.length === 0 || (security.length === 1 && 'bootstrapSetupToken' in security[0]);
    const alternatives = isPublic
      ? []
      : security
          .filter((alternative) => 'sessionCookie' in alternative && !('apiKeyBearer' in alternative))
          .map((alternative) => {
            const scopes = alternative.sessionCookie;
            return {
              operations: scopes.filter((scope) => scope !== 'installation'),
              installation: scopes.includes('installation')
            };
          });
    routes.push([`${method.toUpperCase()} ${path}`, JSON.stringify({ public: isPublic, alternatives })]);
  }
}
routes.sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));
const rules = [...new Set(routes.map(([, rule]) => rule))];
const groups = Object.groupBy(routes, ([route]) => route.match(/^\w+ \/[^/]+\/[^/]+\//)?.[0] ?? '');
const body = Object.entries(groups)
  .map(([prefix, entries]) => {
    const paths = entries.map(
      ([route, rule]) => `    ${JSON.stringify(route.slice(prefix.length))}: ${rules.indexOf(rule)}`
    );
    return `  ${JSON.stringify(prefix)}: {\n${paths.join(',\n')}\n  }`;
  })
  .join(',\n');
await writeFile(
  join(consoleRoot, 'src/lib/management/requirements.ts'),
  `${generatedHeader('generate-requirements.mjs')}import type { components } from './schema';

export type ManagementOperation = components['schemas']['ManagementOperation'];

export type Alternative = {
  readonly operations: readonly ManagementOperation[];
  readonly installation: boolean;
};

export type Requirement = {
  readonly public: boolean;
  readonly alternatives: readonly Alternative[];
};

export const MANAGEMENT_RULES = [
  ${rules.join(',\n  ')}
] as const satisfies readonly Requirement[];

const routeGroups = {
${body}
} as const satisfies Record<string, Record<string, number>>;

type Groups = typeof routeGroups;
export type ManagementRoute = {
  [Prefix in keyof Groups]: \`\${Prefix}\${keyof Groups[Prefix] & string}\`
}[keyof Groups];

export const MANAGEMENT_REQUIREMENTS = Object.fromEntries(
  Object.entries(routeGroups).flatMap(([prefix, paths]) =>
    Object.entries(paths).map(([path, rule]) => [prefix + path, rule])
  )
) as Readonly<Record<ManagementRoute, number>>;
`
);
