import path from 'node:path';
import { RuleTester } from 'eslint';
import tseslint from 'typescript-eslint';
import { describe, it } from 'vitest';
import featureBoundary from '../../eslint/feature-boundary.mjs';

RuleTester.describe = describe;
RuleTester.it = it;
RuleTester.itOnly = it.only;

const inLib = (file: string) => path.resolve('src/lib', file);
const shared = [{ messageId: 'shared' }];
const test = [{ messageId: 'test' }];
const routes = [{ messageId: 'routes' }];
const barrel = [{ messageId: 'barrel' }];

new RuleTester({ languageOptions: { parser: tseslint.parser } }).run(
  'feature-boundary',
  featureBoundary,
  {
    valid: [
      {
        filename: inLib('features/exports/SinkEditor.svelte.ts'),
        code: "import { a } from '#lib/features/exports/api.js'; import { b } from './parts/form.js'; import { c } from '#lib/features/routes/api.js'; import { d } from '../routes/routeEditor.js'; import { e } from '#lib/components/x.js';"
      },
      {
        filename: path.resolve('src/routes/exports/+page.ts'),
        code: "import { a } from '#lib/features/exports/api.js'; import { b } from './form.js';"
      },
      {
        filename: inLib('shell/Sidebar.ts'),
        code: "import { a } from '#lib/components/Menu.js'; import { b } from '../management/http.js'; export { c } from '../format.js'; import { d } from 'svelte';"
      }
    ],
    invalid: [
      {
        filename: inLib('components/Picker.ts'),
        code: "import { a } from '#lib/features/exports/api.js'; import { b } from '../features/exports/api.js';",
        errors: [...shared, ...shared]
      },
      {
        filename: inLib('format.ts'),
        code: "import type { A } from './features/exports/api.js'; export type { A };",
        errors: shared
      },
      {
        filename: inLib('format.ts'),
        code: "export type A = import('#lib/features/exports/api.js').Sink;",
        errors: shared
      },
      {
        filename: inLib('format.ts'),
        code: "export { a } from './features/routes'; export { b } from '#lib/features/exports';",
        errors: [...shared, ...shared]
      },
      {
        filename: inLib('features/exports/SinkEditor.svelte.ts'),
        code: "import { a } from '#lib/features/routes/index.js'; export { a };",
        errors: barrel
      },
      {
        filename: inLib('features/exports/api.ts'),
        code: "import { a } from '#lib/session/test/transport.js'; import { b } from './test/fixture.js'; import { c } from './api.test.js'; import { d } from '../../../../tests/unit/support/eventually.js'; import { e } from '#test/eventually.js'; export { a, b, c, d, e };",
        errors: [...test, ...test, ...test, ...test, ...test]
      },
      {
        filename: path.resolve('src/routes/exports/+page.ts'),
        code: "import { a } from '#lib/session/test/transport.js'; export { a };",
        errors: test
      },
      {
        filename: inLib('shell/Sidebar.ts'),
        code: "import { a } from '../../routes/exports/+page.js'; export { a };",
        errors: routes
      }
    ]
  }
);
