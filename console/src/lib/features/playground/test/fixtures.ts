export function playgroundResponse(outputText: string, overrides: Record<string, unknown> = {}) {
  return {
    id: 'response',
    model: 'route-a',
    output_text: outputText,
    latency_ms: 1,
    routing: [],
    tool_calls: [],
    ...overrides
  };
}
