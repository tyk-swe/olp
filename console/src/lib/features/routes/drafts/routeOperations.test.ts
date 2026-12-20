import { describe, expect, it } from 'vitest';

import { surfacesFor } from './routeOperations.js';

describe('surfacesFor', () => {
  it('offers the native surface for duplex realtime simulation', () => {
    expect(surfacesFor('realtime')).toEqual(['openai', 'native', 'gemini']);
  });

  it('offers the standard OpenAI surface for embeddings', () => {
    expect(surfacesFor('embeddings')).toEqual(['openai']);
  });
});
