import sveltePlugin from 'prettier-plugin-svelte';

export default {
  plugins: [sveltePlugin],
  printWidth: 120,
  objectWrap: 'collapse',
  singleQuote: true,
  trailingComma: 'none',
  overrides: [{ files: '*.svelte', options: { parser: 'svelte' } }]
};
