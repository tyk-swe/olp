<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { requestKeys } from '#lib/domain/requests/api.js';
  import { formatDate } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { getRequestPayload, type RequestDetail, type RequestPayload } from './api.js';

  type ViewMode = 'structured' | 'raw';

  type StructuredMessage = { role: string; content: string };

  let { data }: { data: RequestDetail } = $props();

  const role = useRole();
  const canReadPayload = $derived(role.allows('GET /api/v1/requests/{request_id}/payload'));

  let expanded = $state(false);
  let viewMode = $state<ViewMode>('structured');

  $effect(() => {
    void data.id;
    expanded = false;
    viewMode = 'structured';
  });

  const payloadQuery = createQuery(() => ({
    queryKey: requestKeys.payload(data.id),
    queryFn: ({ signal }) => getRequestPayload(data.id, signal),
    enabled: Boolean(data.local_payload_available) && canReadPayload && expanded,
    retry: false
  }));

  const VIEW_MODES = [
    { value: 'structured', label: 'Structured' },
    { value: 'raw', label: 'Raw JSON' }
  ] as const;

  function formatBytes(bytes: number): string {
    if (bytes < 1024) return `${bytes} B`;
    if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KiB`;
    return `${(bytes / (1024 * 1024)).toFixed(2)} MiB`;
  }

  function renderContent(value: unknown): string {
    if (typeof value === 'string') return value;
    if (Array.isArray(value)) {
      const parts = value
        .map((part) => {
          if (typeof part === 'string') return part;
          if (part && typeof part === 'object' && 'text' in part && typeof part.text === 'string') return part.text;
          return JSON.stringify(part, null, 2);
        })
        .filter(Boolean);
      return parts.join('\n');
    }
    if (value == null) return '';
    return JSON.stringify(value, null, 2);
  }

  function extractStructuredMessages(payload: RequestPayload): {
    messages: StructuredMessage[];
    fallbackInput: string | null;
  } {
    const messages: StructuredMessage[] = [];
    const input = payload.input;
    let extractedInput = false;

    if (input && typeof input === 'object' && !Array.isArray(input)) {
      for (const sysKey of ['system', 'instructions', 'preamble'] as const) {
        if (sysKey in input && input[sysKey] != null) {
          const text = renderContent(input[sysKey]).trim();
          if (text) {
            messages.push({ role: 'system', content: text });
            extractedInput = true;
          }
        }
      }
      if (Array.isArray(input.messages)) {
        for (const item of input.messages) {
          if (item && typeof item === 'object') {
            const record = item as Record<string, unknown>;
            const roleName = typeof record.role === 'string' && record.role.trim() ? record.role.trim() : 'message';
            const text = renderContent(record.content);
            messages.push({ role: roleName, content: text });
          }
        }
        extractedInput = true;
      } else if ('input' in input && input.input != null) {
        if (typeof input.input === 'string') {
          messages.push({ role: 'user', content: input.input });
          extractedInput = true;
        } else if (Array.isArray(input.input)) {
          for (const item of input.input) {
            if (typeof item === 'string') {
              messages.push({ role: 'user', content: item });
            } else if (item && typeof item === 'object') {
              const record = item as Record<string, unknown>;
              const roleName = typeof record.role === 'string' && record.role.trim() ? record.role.trim() : 'user';
              messages.push({ role: roleName, content: renderContent(record.content ?? item) });
            }
          }
          extractedInput = true;
        }
      } else if (typeof input.prompt === 'string' && input.prompt) {
        messages.push({ role: 'user', content: input.prompt });
        extractedInput = true;
      }
    }

    const fallbackInput = input && !extractedInput ? JSON.stringify(input, null, 2) : null;
    return { messages, fallbackInput };
  }

  function rawPayloadJson(payload: RequestPayload): string {
    return JSON.stringify({ input: payload.input, output: payload.output, tool_calls: payload.tool_calls }, null, 2);
  }
</script>

{#if data.local_payload_available || data.local_payload_expires_at}
  <section class="card captured-payload" aria-labelledby="captured-payload-title">
    <div class="payload-header">
      <div>
        <h2 id="captured-payload-title">Captured payload</h2>
        {#if data.local_payload_available}
          <p class="section-help">Redacted locally retained payload. Loading content records an audit log entry.</p>
        {:else if data.local_payload_expires_at}
          <p class="section-help">
            Local retention expired on {formatDate(data.local_payload_expires_at)}. Payload content is no longer
            available.
          </p>
        {/if}
      </div>
      {#if data.local_payload_available && canReadPayload}
        <Button small onclick={() => (expanded = !expanded)} aria-expanded={expanded}>
          {expanded ? 'Hide payload' : 'Load captured payload'}
        </Button>
      {/if}
    </div>

    {#if data.local_payload_available && !canReadPayload}
      <p class="muted payload-note">
        You need the &ldquo;Read captured request payloads&rdquo; permission to inspect captured payload content.
      </p>
    {:else if data.local_payload_available && expanded}
      <div class="payload-body">
        <QueryView
          query={payloadQuery}
          loading="Loading redacted payload…"
          failure={errorMessage(payloadQuery.error, 'The captured payload could not be loaded.')}
          retryLabel="Try again"
        >
          {#if payloadQuery.data}
            {@const payload = payloadQuery.data}
            {@const structured = extractStructuredMessages(payload)}
            {@const rawJson = rawPayloadJson(payload)}
            <Callout tone="info">
              <strong>Redacted payload</strong> · Access recorded in audit log · {formatBytes(payload.byte_size)} · Captured
              {formatDate(payload.captured_at)} · Expires {formatDate(payload.expires_at)}
            </Callout>

            <div class="payload-toolbar">
              <SegmentedRadioGroup
                label="Payload view"
                name="captured-payload-view"
                value={viewMode}
                items={VIEW_MODES}
                hideLabel
                onChange={(value) => {
                  if (value === 'structured' || value === 'raw') viewMode = value;
                }}
              />
              <CopyButton value={rawJson} label="Copy JSON" context="captured payload JSON" />
            </div>

            {#if viewMode === 'raw'}
              <CodeBlock maxHeight="24rem" label="Captured payload JSON" code={rawJson} />
            {:else}
              <div class="structured-view">
                {#if structured.messages.length > 0}
                  <div class="payload-group">
                    <h3>Input messages</h3>
                    <ul class="message-list">
                      {#each structured.messages as message, idx (`${idx}-${message.role}`)}
                        <li class="message-item">
                          <div class="message-head">
                            <StatusBadge
                              tone={message.role === 'system'
                                ? 'neutral'
                                : message.role === 'assistant'
                                  ? 'success'
                                  : 'accent'}
                              label={message.role}
                            />
                            <CopyButton
                              value={message.content}
                              label="Copy"
                              context={`${message.role} message ${idx + 1}`}
                            />
                          </div>
                          <CodeBlock
                            maxHeight="24rem"
                            label={`${message.role} message ${idx + 1}`}
                            code={message.content || '—'}
                          />
                        </li>
                      {/each}
                    </ul>
                  </div>
                {:else if structured.fallbackInput}
                  <div class="payload-group">
                    <div class="group-head">
                      <h3>Input</h3>
                      <CopyButton value={structured.fallbackInput} label="Copy input" context="captured input" />
                    </div>
                    <CodeBlock maxHeight="24rem" label="Captured input" code={structured.fallbackInput} />
                  </div>
                {/if}

                {#if payload.output != null}
                  <div class="payload-group">
                    <div class="group-head">
                      <h3>Output</h3>
                      <CopyButton value={payload.output} label="Copy output" context="captured output" />
                    </div>
                    <CodeBlock maxHeight="24rem" label="Captured output" code={payload.output || '—'} />
                  </div>
                {/if}

                {#if payload.tool_calls && payload.tool_calls.length > 0}
                  {@const toolCallsJson = JSON.stringify(payload.tool_calls, null, 2)}
                  <div class="payload-group">
                    <div class="group-head">
                      <h3>Tool calls ({payload.tool_calls.length})</h3>
                      <CopyButton value={toolCallsJson} label="Copy tool calls" context="captured tool calls" />
                    </div>
                    <CodeBlock maxHeight="24rem" label="Captured tool calls" code={toolCallsJson} />
                  </div>
                {/if}

                {#if structured.messages.length === 0 && !structured.fallbackInput && payload.output == null && (!payload.tool_calls || payload.tool_calls.length === 0)}
                  <p class="muted">No payload fields were recorded by the capture policy.</p>
                {/if}
              </div>
            {/if}
          {/if}
        </QueryView>
      </div>
    {/if}
  </section>
{/if}

<style>
  .captured-payload {
    margin-top: var(--space);
    padding: var(--pad-card);
  }
  .payload-header {
    display: flex;
    flex-wrap: wrap;
    align-items: flex-start;
    justify-content: space-between;
    gap: 0.75rem;
  }
  .payload-note {
    margin-top: 0.75rem;
  }
  .payload-body {
    margin-top: var(--space);
    display: flex;
    flex-direction: column;
    gap: var(--space);
  }
  .payload-toolbar {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem;
  }
  .structured-view {
    display: flex;
    flex-direction: column;
    gap: var(--space);
  }
  .payload-group {
    display: flex;
    flex-direction: column;
    gap: 0.5rem;
  }
  .group-head,
  .message-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
  }
  .message-list {
    display: flex;
    flex-direction: column;
    gap: 0.75rem;
    list-style: none;
    padding: 0;
    margin: 0;
  }
  .message-item {
    display: flex;
    flex-direction: column;
    gap: 0.375rem;
    padding: 0.75rem;
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-field);
    background: var(--surface-subtle, var(--surface));
  }
  .captured-payload :global(.code-block) {
    margin: 0;
  }
</style>
