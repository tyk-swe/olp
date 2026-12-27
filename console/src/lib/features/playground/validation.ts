import { isJsonObject, parseJson as parseJsonValue } from '#lib/editing/json.js';
import { nativeObject, replaceNative, type NativeObject } from '#lib/nativeJson.js';
import type { PlaygroundOperation } from '#lib/requestTemplates.js';
import type {
  InspectRoutingInput,
  PlaygroundImageAttachment,
  PlaygroundMessage,
  PlaygroundRequest,
  PlaygroundResponseFormat,
  PlaygroundToolChoice,
  PlaygroundRunLimits,
  PlaygroundToolExecutionMode
} from './api';
import { MAX_PLAYGROUND_PAYLOAD_BYTES, estimateJsonBytes, validateAttachmentList } from './imageAttachments';
import { nativeOperationRequest } from './nativeOperation';
import type { Composer, Mode, PlaygroundPlan, PlaygroundSurface } from './playgroundPlan';
import { fail, parseNativeValue, type Outcome } from './publicGateway';
import { parseRoutingPreferences } from './routingPreferences';

export { parseRoutingPreferences } from './routingPreferences';

export type PlaygroundToolSource = 'inline' | 'toolsets' | 'mcp_servers';

export type PlaygroundTool = NonNullable<PlaygroundRequest['tools']>[number];
export type ResponseFormatMode = 'text' | 'json_object' | 'json_schema';
export type ToolChoiceSelection = 'auto' | 'none' | 'required' | `tool:${string}`;
export type PlaygroundResponseSchema = {
  type: 'json_schema';
  name: string;
  strict: true;
  schema: Record<string, unknown>;
};

type BasicRequestInput = {
  model: string;
  input: string;
  inputAttachments?: PlaygroundImageAttachment[];
  system?: string;
  messages?: PlaygroundMessage[];
  mode: Mode;
  temperature: string;
  topP?: string;
  maxOutputTokens: string;
  toolsJson: string;
  toolChoice?: ToolChoiceSelection;
  responseFormat?: ResponseFormatMode;
  toolSource?: PlaygroundToolSource;
  selectedMcpServerIds?: string[];
  selectedToolsetIds?: string[];
  toolExecutionMode?: PlaygroundToolExecutionMode;
  maxIterations?: string;
  maxToolCalls?: string;
  approvedTools?: string[];
  schemaJson: string;
};

type SubmitRequestInput = BasicRequestInput & {
  advanced: boolean;
  surface: PlaygroundSurface;
  operation: PlaygroundOperation;
  routing: string;
  rawJson: string;
  stream: boolean;
};

type InspectionRequestInput = {
  composer: Composer;
  model: string;
  operation: PlaygroundOperation;
  rawJson: string;
  routing: string;
  stream: boolean;
  simulateKeyId: string;
  simulateSeed: string;
  plan: PlaygroundPlan;
};

function parseJson(value: string): Outcome<unknown> {
  const parsed = parseJsonValue(value);
  return parsed.ok ? { ok: true, value: parsed.value } : fail('Enter valid JSON.');
}

function parseTool(value: unknown): PlaygroundTool | null {
  if (!isJsonObject(value)) return null;
  const { name, description, input_schema } = value;
  if (typeof name !== 'string' || !name.trim()) return null;
  if (description !== undefined && typeof description !== 'string') return null;
  if (!Object.hasOwn(value, 'input_schema')) return null;
  return { name: name.trim(), ...(description === undefined ? {} : { description }), input_schema };
}

export function parseTools(value: string): Outcome<PlaygroundTool[] | undefined> {
  if (!value.trim()) return { ok: true, value: undefined };
  const parsed = parseJson(value);
  if (!parsed.ok) return parsed;
  if (!Array.isArray(parsed.value))
    return fail('Tools must be an array of name, description, and input_schema objects.');
  const tools = parsed.value.map(parseTool);
  if (tools.some((tool) => tool === null))
    return fail('Tools must be an array of name, description, and input_schema objects.');
  return { ok: true, value: tools.filter((tool): tool is PlaygroundTool => tool !== null) };
}

export function parseResponseSchema(value: string): Outcome<PlaygroundResponseSchema | undefined> {
  if (!value.trim()) return { ok: true, value: undefined };
  const parsed = parseJson(value);
  if (!parsed.ok) return parsed;
  if (!isJsonObject(parsed.value)) return fail('The response schema must be a JSON object.');
  return { ok: true, value: { type: 'json_schema', name: 'playground_response', strict: true, schema: parsed.value } };
}

export function parseResponseFormat(
  mode: ResponseFormatMode | undefined,
  schemaJson: string
): Outcome<PlaygroundResponseFormat | undefined> {
  if (!mode || mode === 'text') return { ok: true, value: undefined };
  if (mode === 'json_object') return { ok: true, value: { type: 'json_object' } };
  return parseResponseSchema(schemaJson);
}

export function parseToolChoice(
  selection: ToolChoiceSelection | undefined,
  tools: readonly PlaygroundTool[] | undefined
): Outcome<PlaygroundToolChoice | undefined> {
  if (!selection) return { ok: true, value: undefined };
  const hasTools = Boolean(tools && tools.length > 0);
  if (!hasTools) {
    if (selection === 'auto') return { ok: true, value: undefined };
    return fail('Add at least one tool before setting tool choice.');
  }
  if (selection === 'auto' || selection === 'none' || selection === 'required') {
    return { ok: true, value: selection };
  }
  if (selection.startsWith('tool:')) {
    const name = selection.slice(5).trim();
    if (!name || !tools?.some((tool) => tool.name === name)) {
      return fail('Select a defined tool for tool choice.');
    }
    return { ok: true, value: { type: 'function', function: { name } } };
  }
  return fail('Choose a valid tool choice.');
}

export function parseTemperature(value: string): Outcome<number | undefined> {
  const trimmed = value.trim();
  if (!trimmed) return { ok: true, value: undefined };
  const temperature = Number(trimmed);
  if (!Number.isFinite(temperature) || temperature < 0 || temperature > 2)
    return fail('Temperature must be from 0 through 2.');
  return { ok: true, value: temperature };
}

export function parseTopP(value: string): Outcome<number | undefined> {
  const trimmed = value.trim();
  if (!trimmed) return { ok: true, value: undefined };
  const topP = Number(trimmed);
  if (!Number.isFinite(topP) || topP < 0 || topP > 1) return fail('Top P must be from 0 through 1.');
  return { ok: true, value: topP };
}

export function parseMaxOutputTokens(value: string): Outcome<number | undefined> {
  const trimmed = value.trim();
  if (!trimmed) return { ok: true, value: undefined };
  const tokens = Number(trimmed);
  if (!Number.isInteger(tokens) || tokens < 1 || tokens > 1_048_576)
    return fail('Maximum output tokens must be from 1 through 1048576.');
  return { ok: true, value: tokens };
}

export function parseMaxIterations(value: string): Outcome<number | undefined> {
  const trimmed = value.trim();
  if (!trimmed) return { ok: true, value: undefined };
  const n = Number(trimmed);
  if (!Number.isInteger(n) || n < 1 || n > 16) return fail('Max iterations must be an integer from 1 through 16.');
  return { ok: true, value: n };
}

export function parseMaxToolCalls(value: string): Outcome<number | undefined> {
  const trimmed = value.trim();
  if (!trimmed) return { ok: true, value: undefined };
  const n = Number(trimmed);
  if (!Number.isInteger(n) || n < 1 || n > 32) return fail('Max tool calls must be an integer from 1 through 32.');
  return { ok: true, value: n };
}

function playgroundRequestOperation(operation: PlaygroundOperation): PlaygroundRequest['operation'] {
  switch (operation) {
    case 'generation':
    case 'token_count':
    case 'embeddings':
    case 'moderation':
    case 'rerank':
      return operation;
    default:
      return undefined;
  }
}

function parseAdvancedRequest(
  operation: PlaygroundOperation,
  model: string,
  rawJson: string
): Outcome<Record<string, unknown>> {
  if (operation === 'translation') return { ok: true, value: { model } };
  const raw = parseNativeValue(rawJson, 'The request document must be valid JSON.');
  if (!raw.ok) return raw;
  if (!nativeObject(raw.value)) return fail('The request document must be a JSON object.');
  return { ok: true, value: raw.value };
}

function parseRequestControls(
  input: Pick<
    SubmitRequestInput,
    | 'mode'
    | 'temperature'
    | 'topP'
    | 'maxOutputTokens'
    | 'toolsJson'
    | 'toolChoice'
    | 'responseFormat'
    | 'toolSource'
    | 'selectedMcpServerIds'
    | 'selectedToolsetIds'
    | 'toolExecutionMode'
    | 'maxIterations'
    | 'maxToolCalls'
    | 'approvedTools'
    | 'schemaJson'
  >
): Outcome<
  Pick<
    PlaygroundRequest,
    | 'temperature'
    | 'top_p'
    | 'max_output_tokens'
    | 'tools'
    | 'tool_choice'
    | 'mcp_servers'
    | 'toolsets'
    | 'tool_execution_mode'
    | 'run_limits'
    | 'approved_tools'
    | 'response_format'
  >
> {
  const temperature = parseTemperature(input.temperature);
  if (!temperature.ok) return temperature;
  const topP = parseTopP(input.topP ?? '');
  if (!topP.ok) return topP;
  const maxOutputTokens = parseMaxOutputTokens(input.maxOutputTokens);
  if (!maxOutputTokens.ok) return maxOutputTokens;

  const toolSource = input.toolSource ?? 'inline';
  let tools: PlaygroundTool[] | undefined;
  let toolChoice: PlaygroundToolChoice | undefined;
  let mcpServers: string[] | undefined;
  let toolsets: string[] | undefined;
  let toolExecutionMode: PlaygroundToolExecutionMode | undefined;
  let runLimits: PlaygroundRunLimits | undefined;
  let approvedTools: string[] | undefined;

  if (input.mode === 'tools') {
    if (toolSource === 'inline') {
      const parsedTools = parseTools(input.toolsJson);
      if (!parsedTools.ok) return parsedTools;
      tools = parsedTools.value;
      const choice = parseToolChoice(input.toolChoice, tools);
      if (!choice.ok) return choice;
      toolChoice = choice.value;
    } else {
      const servers = toolSource === 'mcp_servers' ? (input.selectedMcpServerIds ?? []).filter(Boolean) : [];
      const sets = toolSource === 'toolsets' ? (input.selectedToolsetIds ?? []).filter(Boolean) : [];
      if (toolSource === 'mcp_servers' && servers.length === 0) {
        return fail('Select at least one registered MCP server.');
      }
      if (toolSource === 'toolsets' && sets.length === 0) {
        return fail('Select at least one published toolset.');
      }
      const maxIter = parseMaxIterations(input.maxIterations ?? '');
      if (!maxIter.ok) return maxIter;
      const maxCalls = parseMaxToolCalls(input.maxToolCalls ?? '');
      if (!maxCalls.ok) return maxCalls;
      if (servers.length > 0) mcpServers = servers;
      if (sets.length > 0) toolsets = sets;
      toolExecutionMode = input.toolExecutionMode ?? 'validate';
      if (maxIter.value !== undefined || maxCalls.value !== undefined) {
        runLimits = {
          ...(maxIter.value !== undefined ? { max_iterations: maxIter.value } : {}),
          ...(maxCalls.value !== undefined ? { max_tool_calls: maxCalls.value } : {})
        };
      }
      if (input.approvedTools?.length) {
        approvedTools = [...new Set(input.approvedTools)];
      }
    }
  }

  const effectiveFormat: ResponseFormatMode =
    input.mode === 'structured' ? (input.responseFormat ?? 'json_schema') : 'text';
  const responseFormat = parseResponseFormat(effectiveFormat, input.schemaJson);
  if (!responseFormat.ok) return responseFormat;
  return {
    ok: true,
    value: {
      temperature: temperature.value,
      top_p: topP.value,
      max_output_tokens: maxOutputTokens.value,
      tools,
      ...(toolChoice !== undefined ? { tool_choice: toolChoice } : {}),
      ...(mcpServers ? { mcp_servers: mcpServers } : {}),
      ...(toolsets ? { toolsets } : {}),
      ...(toolExecutionMode ? { tool_execution_mode: toolExecutionMode } : {}),
      ...(runLimits ? { run_limits: runLimits } : {}),
      ...(approvedTools ? { approved_tools: approvedTools } : {}),
      response_format: responseFormat.value
    }
  };
}

function inspectionNativeRequest(
  rawJson: string,
  model: string,
  dialect: string,
  stream: boolean
): Outcome<NativeObject> {
  const request = nativeOperationRequest(rawJson, model, dialect);
  if (!request.ok || dialect !== 'openai-completions') return request;
  const withStream = replaceNative(request.value, ['stream'], stream);
  return nativeObject(withStream)
    ? { ok: true, value: withStream }
    : fail('The native operation request must be a JSON object.');
}

export function buildInspectionInput(input: InspectionRequestInput): Outcome<InspectRoutingInput> {
  const preferences = parseRoutingPreferences(input.routing);
  if (!preferences.ok) return preferences;
  const route = input.model.trim();
  const base: InspectRoutingInput = {
    route,
    operation: input.operation,
    surface: input.plan.inspection.surface,
    mode: input.plan.inspection.mode,
    preferences: preferences.value,
    apiKeyId: input.simulateKeyId || null,
    seed: input.simulateSeed,
    clientContract: input.plan.inspection.clientContract
  };
  if (input.composer !== 'advanced' || input.plan.kind === 'realtime') return { ok: true, value: base };
  const dialect = input.plan.inspection.dialect;
  const request =
    input.plan.inspection.registeredNative || dialect === 'openai-completions'
      ? inspectionNativeRequest(input.rawJson, route, dialect ?? '', input.stream)
      : parseAdvancedRequest(input.operation, route, input.rawJson);
  if (!request.ok) return request;
  return { ok: true, value: { ...base, request: request.value, dialect } };
}

export function composeMessages(
  history: PlaygroundMessage[],
  prompt: string,
  promptAttachments: PlaygroundImageAttachment[] = []
): PlaygroundMessage[] {
  const messages = history.filter(
    (message) =>
      message.content.trim() !== '' ||
      (message.attachments?.length ?? 0) > 0 ||
      (message.role === 'assistant' && (message.tool_calls?.length ?? 0) > 0)
  );
  if (prompt.trim() || promptAttachments.length > 0) {
    messages.push({
      role: 'user',
      content: prompt,
      ...(promptAttachments.length > 0 ? { attachments: promptAttachments.map((att) => ({ ...att })) } : {})
    });
  }
  return messages;
}

function validateBasicAttachments(
  messages: PlaygroundMessage[] | undefined,
  inputAttachments: PlaygroundImageAttachment[] | undefined
): Outcome<void> {
  if (messages?.length) {
    for (const msg of messages) {
      if (msg.attachments?.length) {
        if (msg.role !== 'user') return fail('Image attachments are supported on user turns only.');
        const checked = validateAttachmentList(msg.attachments);
        if (!checked.ok) return checked;
      }
    }
    return { ok: true, value: undefined };
  }
  if (inputAttachments?.length) {
    return validateAttachmentList(inputAttachments);
  }
  return { ok: true, value: undefined };
}

function toOpenAIMessageContent(message: PlaygroundMessage): string | Array<Record<string, unknown>> {
  if (!message.attachments?.length) return message.content;
  const parts: Array<Record<string, unknown>> = [];
  if (message.content !== '') {
    parts.push({ type: 'text', text: message.content });
  }
  for (const att of message.attachments) {
    parts.push({
      type: 'image_url',
      image_url: { url: att.url.trim(), ...(att.detail ? { detail: att.detail } : {}) }
    });
  }
  return parts;
}

export function buildStrictBasicRequest(input: BasicRequestInput): Outcome<NativeObject> {
  const model = input.model.trim();
  const hasAttachments = Boolean(input.inputAttachments?.length);
  if (!input.messages?.length && !input.input.trim() && !hasAttachments) return fail('Enter a prompt.');
  const attachmentCheck = validateBasicAttachments(input.messages, input.inputAttachments);
  if (!attachmentCheck.ok) return attachmentCheck;
  const system = input.system?.trim();
  const rawMessages: PlaygroundMessage[] = input.messages?.length
    ? input.messages
    : [{ role: 'user', content: input.input, ...(hasAttachments ? { attachments: input.inputAttachments } : {}) }];
  const messages = rawMessages.map((msg) => ({
    role: msg.role,
    content: toOpenAIMessageContent(msg),
    ...(msg.role === 'tool' && msg.tool_call_id ? { tool_call_id: msg.tool_call_id } : {}),
    ...(msg.role === 'assistant' && msg.tool_calls?.length
      ? {
          tool_calls: msg.tool_calls.map((call) => ({
            id: call.id,
            type: 'function',
            function: { name: call.name, arguments: call.arguments || '{}' }
          }))
        }
      : {})
  }));
  const controls = parseRequestControls(input);
  if (!controls.ok) return controls;
  const responseFormat =
    controls.value.response_format?.type === 'json_schema'
      ? {
          type: 'json_schema',
          json_schema: {
            name: controls.value.response_format.name,
            strict: true,
            schema: controls.value.response_format.schema
          }
        }
      : controls.value.response_format?.type === 'json_object'
        ? { type: 'json_object' }
        : undefined;
  const payload = {
    model,
    messages: system ? [{ role: 'system', content: system }, ...messages] : messages,
    ...(controls.value.temperature === undefined ? {} : { temperature: controls.value.temperature }),
    ...(controls.value.top_p === undefined ? {} : { top_p: controls.value.top_p }),
    ...(controls.value.max_output_tokens === undefined ? {} : { max_tokens: controls.value.max_output_tokens }),
    ...(controls.value.tools?.length
      ? {
          tools: controls.value.tools.map((tool) => ({
            type: 'function',
            function: {
              name: tool.name,
              ...(tool.description === undefined ? {} : { description: tool.description }),
              parameters: tool.input_schema
            }
          }))
        }
      : {}),
    ...(controls.value.tool_choice !== undefined ? { tool_choice: controls.value.tool_choice } : {}),
    ...(responseFormat ? { response_format: responseFormat } : {})
  };
  const serialized = JSON.stringify(payload);
  if (new TextEncoder().encode(serialized).byteLength >= MAX_PLAYGROUND_PAYLOAD_BYTES) {
    return fail('Total request size with attached images must stay under 10 MiB.');
  }
  const parsed = parseNativeValue(serialized, 'The Chat request must be valid JSON.');
  if (!parsed.ok) return parsed;
  return nativeObject(parsed.value)
    ? { ok: true, value: parsed.value }
    : fail('The Chat request must be a JSON object.');
}

export function buildPlaygroundRequest(input: SubmitRequestInput): Outcome<PlaygroundRequest> {
  const routing = parseRoutingPreferences(input.routing);
  if (!routing.ok) return routing;
  const model = input.model.trim();
  if (input.advanced) {
    const request = parseAdvancedRequest(input.operation, model, input.rawJson);
    if (!request.ok) return request;
    return {
      ok: true,
      value: {
        routing: routing.value,
        model,
        surface: input.surface,
        operation: playgroundRequestOperation(input.operation),
        request: request.value,
        stream: input.stream ? true : undefined
      }
    };
  }
  const hasMessages = Boolean(input.messages && input.messages.length > 0);
  const hasInputAttachments = Boolean(input.inputAttachments && input.inputAttachments.length > 0);
  if (!hasMessages && !input.input.trim() && !hasInputAttachments) return fail('Enter a prompt.');
  const attachmentCheck = validateBasicAttachments(input.messages, input.inputAttachments);
  if (!attachmentCheck.ok) return attachmentCheck;
  const controls = parseRequestControls(input);
  if (!controls.ok) return controls;
  const system = input.system?.trim() ? input.system.trim() : undefined;
  const payload: PlaygroundRequest = {
    routing: routing.value,
    model,
    ...(hasMessages
      ? { messages: input.messages }
      : { input: input.input, ...(hasInputAttachments ? { attachments: input.inputAttachments } : {}) }),
    ...(system !== undefined ? { system } : {}),
    surface: input.surface,
    stream: input.stream ? true : undefined,
    ...controls.value
  };
  if (estimateJsonBytes(payload) >= MAX_PLAYGROUND_PAYLOAD_BYTES) {
    return fail('Total request size with attached images must stay under 10 MiB.');
  }
  return { ok: true, value: payload };
}
