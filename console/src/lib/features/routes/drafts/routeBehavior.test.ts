import { describe, expect, it } from 'vitest';

import { parseSelectors } from './routeBehavior.js';

describe('route selector input', () => {
  it('accepts empty input and valid model and plugin constraints', () => {
    expect(parseSelectors('  ')).toEqual([]);
    const selectors = [
      {
        id: 'large',
        when: {
          operations: ['generation'],
          streaming: true,
          min_input_tokens: 10,
          attribution: { tier: ['enterprise', 'pro'], env: ['eu'] },
          classifier: { route: 'classifier', labels: ['technical'], timeout_ms: 1000, min_score: 0.8 }
        },
        tags: ['large']
      },
      { id: 'plugin', when: { plugin: { digest: 'digest' } }, route: 'other' }
    ];
    expect(parseSelectors(JSON.stringify(selectors))).toEqual(selectors);
  });

  it('tolerates null optional fields in copy-pasted selector JSON', () => {
    const pasted = [
      {
        id: 'large',
        when: {
          operations: null,
          streaming: null,
          min_input_tokens: null,
          max_input_tokens: null,
          attribution: null,
          plugin: null,
          classifier: null
        },
        tags: ['large'],
        route: null
      }
    ];
    expect(parseSelectors(JSON.stringify(pasted))).toEqual([{ id: 'large', when: {}, tags: ['large'] }]);
  });

  it.each([
    ['{', /JSON array/i],
    ['{}', /JSON array/i],
    ['[{"id":"one"}]', /when object/i],
    ['[{"id":"one","when":{"streaming":"yes"}}]', /when\.streaming/i],
    ['[{"id":"one","when":{"min_input_tokens":1.5}}]', /when\.min_input_tokens/i],
    ['[{"id":"one","when":{"operations":[1]}}]', /when\.operations/i],
    ['[{"id":"one","when":{"attribution":"tier"}}]', /when\.attribution/i],
    ['[{"id":"one","when":{"attribution":{"tier":[]}}}]', /when\.attribution/i],
    ['[{"id":"one","when":{"attribution":{"tier":[1]}}}]', /when\.attribution/i],
    ['[{"id":"one","when":{"attribution":{"":["enterprise"]}}}]', /when\.attribution/i],
    ['[{"id":"one","when":{"unknown":true}}]', /unsupported condition "unknown"/i],
    ['[{"id":"one","when":{"plugin":{"digest":"x","other":1}}}]', /when\.plugin/i],
    ['[{"id":"one","when":{"classifier":{"route":"x","labels":["ok"]}}}]', /when\.classifier/i],
    ['[{"id":"one","when":{"classifier":{"route":"x","labels":["ok"],"timeout_ms":null}}}]', /when\.classifier/i],
    ['[{"id":"one","when":{"classifier":{"route":"x","labels":["ok"],"timeout_ms":0}}}]', /when\.classifier/i],
    ['[{"id":"one","when":{"classifier":{"route":"x","labels":["ok"],"timeout_ms":30001}}}]', /when\.classifier/i],
    [
      '[{"id":"one","when":{"classifier":{"route":"x","labels":["ok"],"timeout_ms":1,"extra":true}}}]',
      /when\.classifier/i
    ],
    ['[{"id":"one","when":{},"tags":[1]}]', /tags must be/i],
    ['[{"id":"one","when":{},"other":true}]', /unsupported field "other"/i]
  ])('refuses malformed selector input %s', (text, pattern) => {
    expect(parseSelectors(text)).toMatch(pattern);
  });
});
