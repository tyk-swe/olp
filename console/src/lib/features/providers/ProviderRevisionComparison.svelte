<script lang="ts">
  import type { ProviderRevisionDiff } from '#lib/features/providers/revisions.js';
  let { revisionDiff }: { revisionDiff: ProviderRevisionDiff | null } =
    $props();

  const flags = $derived(
    revisionDiff
      ? [
          revisionDiff.name_changed && 'Name changed',
          revisionDiff.connector_changed && 'Connector changed',
          revisionDiff.endpoint_changed && 'Endpoint changed',
          revisionDiff.cloud_context_changed && 'Cloud context changed',
          revisionDiff.deployment_changed && 'Deployment changed',
          revisionDiff.api_version_changed && 'API version changed',
          revisionDiff.credential_changed &&
            'Credential version changed (secret remains redacted)',
          revisionDiff.profile_changed && 'Provider profile changed',
          revisionDiff.plugin_changed && 'Plugin digest changed',
          revisionDiff.plugin_options_changed && 'Plugin options changed',
          revisionDiff.serving_binding_changed &&
            'Model serving identity or binding changed',
          revisionDiff.semantic_configuration_changed &&
            'Semantic headers, query settings, or defaults changed',
          revisionDiff.network_configuration_changed &&
            'Network transport configuration changed'
        ].filter((flag) => typeof flag === 'string')
      : []
  );
  const groups = $derived(
    revisionDiff
      ? [
          { title: 'Models added', values: revisionDiff.models_added },
          { title: 'Models changed', values: revisionDiff.models_changed },
          { title: 'Models removed', values: revisionDiff.models_removed },
          {
            title: 'Capabilities added',
            values: revisionDiff.capabilities_added
          },
          {
            title: 'Capabilities removed',
            values: revisionDiff.capabilities_removed
          }
        ].filter((group) => group.values.length)
      : []
  );
</script>

{#if revisionDiff}<div
    class="revision-diff"
    role="region"
    aria-label={`Provider revision ${revisionDiff.from_revision} to ${revisionDiff.to_revision} diff`}
  >
    <h3>
      Revision {revisionDiff.from_revision} to {revisionDiff.to_revision}
    </h3>
    {#if flags.length}<ul class="diff-flags">
        {#each flags as flag (flag)}<li class="badge">{flag}</li>{/each}
      </ul>{/if}
    {#if groups.length}<div class="diff-columns">
        {#each groups as group (group.title)}<div>
            <strong>{group.title}</strong>
            <ul>
              {#each group.values as value (value)}<li>
                  <code>{value}</code>
                </li>{/each}
            </ul>
          </div>{/each}
      </div>{/if}
    {#if !flags.length && !groups.length}<p class="muted">
        These revisions match.
      </p>{/if}
  </div>{/if}

<style>
  .revision-diff {
    display: grid;
    gap: var(--space);
    padding: var(--space);
    border-radius: var(--radius-card);
    background: var(--surface-subtle);
  }
  .diff-flags {
    display: flex;
    flex-wrap: wrap;
    gap: var(--space-tight);
  }
  .diff-flags .badge {
    white-space: normal;
  }
  .diff-columns {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(12rem, 1fr));
    gap: var(--space);
  }
  .diff-columns ul {
    margin-top: 0.35rem;
  }
  .diff-columns li {
    overflow-wrap: anywhere;
  }
  code {
    font-size: var(--text-caption);
  }
</style>
