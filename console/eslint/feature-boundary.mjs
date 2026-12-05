import path from 'node:path';
import { featureOf, lib, onLocalImport, root } from './imports.mjs';

const routes = path.join(root, 'src/routes');

/**
 * @param {string} directory
 * @param {string} file
 */
const outside = (directory, file) =>
  path.relative(directory, file).startsWith('..');
/** @param {string} file */
const isTest = (file) => {
  const parts = path.relative(root, file).split(path.sep);
  return (
    /\.test(\.[jt]s)?$/.test(file) ||
    parts[0] === 'tests' ||
    (parts[0] === 'src' && parts.includes('test'))
  );
};

/** @type {import('eslint').Rule.RuleModule} */
export default {
  meta: {
    type: 'problem',
    schema: [],
    messages: {
      shared:
        'Shared code under src/lib must not import a feature. Move the shared part out of the feature or pass it in.',
      test: 'Only test files import a test file or a test folder. Move what production code needs out of it.',
      routes:
        'src/lib must not import a route. Move the shared part into src/lib.',
      barrel:
        'Import the feature module that owns the behavior directly, not a feature index barrel.'
    }
  },
  create(context) {
    const from = context.filename;
    const owner = featureOf(from);
    /**
     * @param {string} target
     * @returns {string | null}
     */
    const violation = (target) => {
      if (isTest(target)) return 'test';
      if (featureOf(target) !== null && /[\\/]index\.js$/.test(target))
        return 'barrel';
      if (outside(lib, from)) return null;
      if (!outside(routes, target)) return 'routes';
      return owner === null && featureOf(target) !== null ? 'shared' : null;
    };
    return onLocalImport(from, (source, target) => {
      const messageId = violation(target);
      if (messageId) context.report({ node: source, messageId });
    });
  }
};
