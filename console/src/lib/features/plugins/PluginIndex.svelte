<script lang="ts">
  import type { PluginIndex } from './api';
  import { releaseStatus, sourceURL } from './pluginIndex';
  import { formatBytes, formatDate } from '#lib/format.js';

  let { index }: { index: PluginIndex } = $props();
</script>

<section class="card stack-card" aria-labelledby="plugin-index-heading">
  <h2 id="plugin-index-heading">Plugin index</h2>
  <p class="section-help">
    Reviewed for this release and signed with key {index.key_id} on
    {formatDate(index.published_at)}. Browsing installs nothing. Upload a module
    above and OLP links it to a reviewed release only when the digest matches.
    An owner still approves its origins.
  </p>
  <ul>
    {#each index.items as plugin (plugin.name)}
      <li>
        <div class="plugin-head">
          <strong>{plugin.name}</strong>
          <span>{plugin.description}</span>
          <small>
            Maintained by {plugin.maintainer} ·
            <a
              href={plugin.documentation_url}
              target="_blank"
              rel="noreferrer noopener"
            >
              Documentation
            </a>
          </small>
        </div>
        {#each plugin.releases as release (release.digest)}
          <dl class="release">
            <div>
              <dt>Version</dt>
              <dd>
                {release.version}
                <span
                  class="badge"
                  class:success={release.approved}
                  class:warning={release.installed && !release.approved}
                >
                  {releaseStatus(release)}
                </span>
              </dd>
            </div>
            <div>
              <dt>Digest</dt>
              <dd><code class="mono">{release.digest}</code></dd>
            </div>
            <div>
              <dt>Origins</dt>
              <dd>{release.origins.join(', ')}</dd>
            </div>
            <div>
              <dt>Profiles</dt>
              <dd>{release.profiles.join(', ')}</dd>
            </div>
            <div>
              <dt>Module</dt>
              <dd>
                ABI {release.abi_version} · {formatBytes(release.size_bytes)} ·
                <a
                  href={sourceURL(plugin, release)}
                  target="_blank"
                  rel="noreferrer noopener"
                >
                  source at {release.commit.slice(0, 12)}
                </a>
              </dd>
            </div>
          </dl>
        {/each}
      </li>
    {/each}
  </ul>
</section>

<style>
  ul {
    display: grid;
    gap: var(--space);
  }
  li {
    padding-top: var(--space);
    border-top: 1px solid var(--border-hairline);
  }
  .plugin-head {
    display: grid;
    gap: 0.25rem;
  }
  .plugin-head small,
  dt {
    color: var(--foreground-muted);
  }
  .release {
    display: grid;
    gap: 0.375rem;
    margin-top: 0.75rem;
    font-size: var(--text-body-sm);
  }
  .release div {
    display: grid;
    grid-template-columns: 7rem minmax(0, 1fr);
    gap: 0.5rem;
  }
  dd {
    overflow-wrap: anywhere;
  }
</style>
