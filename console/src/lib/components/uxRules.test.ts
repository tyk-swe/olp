import { ESLint } from 'eslint';
import svelte from 'eslint-plugin-svelte';
import { describe, expect, it } from 'vitest';
import { consoleUxPlugin } from '../../../scripts/eslint-ux-rules.mjs';

const linter = new ESLint({
  overrideConfigFile: true,
  overrideConfig: [
    ...svelte.configs['flat/base'],
    {
      files: ['**/*.svelte'],
      plugins: { 'console-ux': consoleUxPlugin },
      rules: {
        'console-ux/no-bare-empty-state': 'error',
        'console-ux/no-raw-loading-text': 'error',
        'console-ux/require-button-busy': 'error',
        'console-ux/require-repeated-button-context': 'error',
        'console-ux/require-form-dialog': 'error',
        'console-ux/no-generic-aria-label': 'error',
        'console-ux/no-bare-numeric-status-badge': 'error',
        'console-ux/no-dangling-aria-controls': 'error',
        'console-ux/no-noninteractive-title': 'error',
        'console-ux/require-unmount-focus-handoff': 'error',
        'console-ux/require-form-field-required': 'error',
        'console-ux/no-backend-jargon': 'error',
        'console-ux/require-filtered-table-status': 'error',
        'console-ux/no-direct-clipboard-write': 'error'
      }
    }
  ]
});

async function lintSvelte(code: string, filePath = 'src/lib/features/example/Example.svelte') {
  const [result] = await linter.lintText(code, { filePath });
  return result.messages.map((message) => message.ruleId);
}

describe('console-ux ESLint rules', () => {
  it('flags bare QueryTable and EmptyState without explanatory body copy', async () => {
    expect(await lintSvelte(`<QueryTable {query} emptyTitle="No items" />`)).toContain(
      'console-ux/no-bare-empty-state'
    );
    expect(await lintSvelte(`<EmptyState title="Nothing here" />`)).toContain('console-ux/no-bare-empty-state');
    expect(
      await lintSvelte(
        `<EmptyState title="Nothing here">{#snippet action()}<Button>Add</Button>{/snippet}</EmptyState>`
      )
    ).toContain('console-ux/no-bare-empty-state');

    expect(
      await lintSvelte(`<QueryTable {query} emptyTitle="No items" emptyText="Create an item to get started." />`)
    ).toEqual([]);
    expect(await lintSvelte(`<EmptyState title="Nothing here">Create an item to get started.</EmptyState>`)).toEqual(
      []
    );
  });

  it('flags raw Loading… status text while allowing Skeleton and sr-only labels', async () => {
    expect(await lintSvelte(`<p role="status">Loading projects…</p>`)).toContain('console-ux/no-raw-loading-text');
    expect(await lintSvelte(`<div class="muted">Loading models...</div>`)).toContain('console-ux/no-raw-loading-text');

    expect(await lintSvelte(`<Skeleton inline label="Loading projects…" />`)).toEqual([]);
    expect(await lintSvelte(`<span class="sr-only">Loading projects…</span>`)).toEqual([]);
    expect(await lintSvelte(`<select><option>Loading projects…</option></select>`)).toEqual([]);
  });

  it('flags non-cancel Buttons disabled on busy flags without busy prop', async () => {
    expect(await lintSvelte(`<Button disabled={saving} onclick={save}>Save</Button>`)).toContain(
      'console-ux/require-button-busy'
    );
    expect(await lintSvelte(`<Button disabled={write.busy} onclick={remove}>Delete</Button>`)).toContain(
      'console-ux/require-button-busy'
    );

    expect(await lintSvelte(`<Button busy={saving} onclick={save}>Save</Button>`)).toEqual([]);
    expect(
      await lintSvelte(`<Button busy={activeKey === 'delete'} disabled={write.busy} onclick={remove}>Delete</Button>`)
    ).toEqual([]);
    expect(await lintSvelte(`<Button disabled={saving} onclick={close}>Cancel</Button>`)).toEqual([]);
    expect(await lintSvelte(`<Button disabled={saving} onclick={close}>Close</Button>`)).toEqual([]);
    expect(await lintSvelte(`<Button disabled={saving} onclick={back}>Back</Button>`)).toEqual([]);
  });

  it('flags raw Dialog with dirty prop, form, or interactive inputs while allowing read-only Dialog and FormDialog', async () => {
    expect(await lintSvelte(`<Dialog title="Edit" {dirty} {busy}><p>Body</p></Dialog>`)).toContain(
      'console-ux/require-form-dialog'
    );
    expect(await lintSvelte(`<Dialog title="Edit" dirty={isDirty}><p>Body</p></Dialog>`)).toContain(
      'console-ux/require-form-dialog'
    );
    expect(
      await lintSvelte(
        `<Dialog title="Create">{#snippet children(close)}<form><button>Save</button></form>{/snippet}</Dialog>`
      )
    ).toContain('console-ux/require-form-dialog');
    expect(await lintSvelte(`<Dialog title="Edit"><InputField label="Name" bind:value={name} /></Dialog>`)).toContain(
      'console-ux/require-form-dialog'
    );
    expect(await lintSvelte(`<Dialog title="Edit"><input bind:value={name} /></Dialog>`)).toContain(
      'console-ux/require-form-dialog'
    );
    expect(
      await lintSvelte(`<Dialog title="Edit"><TextareaField label="Notes" bind:value={notes} /></Dialog>`)
    ).toContain('console-ux/require-form-dialog');

    expect(
      await lintSvelte(
        `<FormDialog title="Edit" {dirty} {busy}><form><InputField label="Name" bind:value={name} /></form></FormDialog>`
      )
    ).toEqual([]);
    expect(await lintSvelte(`<Dialog title="Logs"><CodeBlock>stdout</CodeBlock></Dialog>`)).toEqual([]);
    expect(
      await lintSvelte(
        `<Dialog title="Export"><SegmentedRadioGroup label="Language" /><SelectField label="Lane" /></Dialog>`
      )
    ).toEqual([]);
    expect(
      await lintSvelte(`<Dialog title="Form" {dirty}><form /></Dialog>`, 'src/lib/components/FormDialog.svelte')
    ).toEqual([]);
  });

  it('flags aria-label or aria-labelledby on generic div/span elements without a valid role', async () => {
    expect(await lintSvelte(`<div aria-label="Routing explanation">content</div>`)).toContain(
      'console-ux/no-generic-aria-label'
    );
    expect(await lintSvelte(`<div aria-labelledby="heading-id">content</div>`)).toContain(
      'console-ux/no-generic-aria-label'
    );
    expect(await lintSvelte(`<span aria-label="Status">ok</span>`)).toContain('console-ux/no-generic-aria-label');
    expect(await lintSvelte(`<div role="presentation" aria-label="Ignored">content</div>`)).toContain(
      'console-ux/no-generic-aria-label'
    );
    expect(await lintSvelte(`<div role="none" aria-label="Ignored">content</div>`)).toContain(
      'console-ux/no-generic-aria-label'
    );
    expect(await lintSvelte(`<div role="generic" aria-labelledby="heading-id">content</div>`)).toContain(
      'console-ux/no-generic-aria-label'
    );

    expect(await lintSvelte(`<section aria-label="Routing explanation">content</section>`)).toEqual([]);
    expect(await lintSvelte(`<section aria-labelledby="heading-id">content</section>`)).toEqual([]);
    expect(await lintSvelte(`<div role="region" aria-label="Selected items">content</div>`)).toEqual([]);
    expect(await lintSvelte(`<div role="group" aria-labelledby="heading-id">content</div>`)).toEqual([]);
    expect(await lintSvelte(`<span role="status" aria-label="Live status">ok</span>`)).toEqual([]);
  });

  it('flags bare numeric labels on colored StatusBadge without descriptive text or srLabel', async () => {
    expect(await lintSvelte(`<StatusBadge tone="warning" label={String(item.count)} />`)).toContain(
      'console-ux/no-bare-numeric-status-badge'
    );
    expect(await lintSvelte(`<StatusBadge tone="danger" label="3" />`)).toContain(
      'console-ux/no-bare-numeric-status-badge'
    );
    expect(await lintSvelte(`<StatusBadge tone="success" label={42} />`)).toContain(
      'console-ux/no-bare-numeric-status-badge'
    );
    expect(await lintSvelte(`<StatusBadge tone="warning" label={\`\${item.count}\`} />`)).toContain(
      'console-ux/no-bare-numeric-status-badge'
    );
    expect(await lintSvelte(`<StatusBadge tone="warning">{String(item.count)}</StatusBadge>`)).toContain(
      'console-ux/no-bare-numeric-status-badge'
    );
    expect(await lintSvelte(`<StatusBadge tone="danger">5</StatusBadge>`)).toContain(
      'console-ux/no-bare-numeric-status-badge'
    );

    expect(await lintSvelte(`<StatusBadge tone="warning" label={\`\${item.count} uncharged\`} />`)).toEqual([]);
    expect(await lintSvelte(`<StatusBadge tone="success" label="Complete" />`)).toEqual([]);
    expect(await lintSvelte(`<StatusBadge tone="success" label={\`\${latency} ms\`} />`)).toEqual([]);
    expect(await lintSvelte(`<StatusBadge tone="warning" label={String(item.count)} srLabel="uncharged" />`)).toEqual(
      []
    );
    expect(await lintSvelte(`<StatusBadge tone="neutral" label="3" />`)).toEqual([]);
    expect(await lintSvelte(`<StatusBadge label="3" />`)).toEqual([]);
    expect(await lintSvelte(`<StatusBadge tone="warning" label={status.label} />`)).toEqual([]);
  });

  it('flags generic action Buttons in repeated containers without contextual labels', async () => {
    expect(await lintSvelte(`{#each items as item (item.id)}<Button onclick={edit}>Edit</Button>{/each}`)).toContain(
      'console-ux/require-repeated-button-context'
    );
    expect(await lintSvelte(`{#each items as item (item.id)}<Button onclick={del}>Delete</Button>{/each}`)).toContain(
      'console-ux/require-repeated-button-context'
    );
    expect(await lintSvelte(`{#each items as item (item.id)}<Button onclick={rem}>Remove</Button>{/each}`)).toContain(
      'console-ux/require-repeated-button-context'
    );
    expect(
      await lintSvelte(
        `{#each items as item (item.id)}<Button onclick={toggle}>{item.enabled ? 'Disable' : 'Enable'}</Button>{/each}`
      )
    ).toContain('console-ux/require-repeated-button-context');
    expect(await lintSvelte(`{#each items as item (item.id)}<Button onclick={retry}>Retry</Button>{/each}`)).toContain(
      'console-ux/require-repeated-button-context'
    );
    expect(
      await lintSvelte(`{#each items as item (item.id)}<Button onclick={imp}>Import .pem</Button>{/each}`)
    ).toContain('console-ux/require-repeated-button-context');
    expect(
      await lintSvelte(
        `<QueryTable {query} emptyTitle="None" emptyText="Add one.">{#snippet row(item)}<td><Button onclick={edit}>Edit</Button></td>{/snippet}</QueryTable>`
      )
    ).toContain('console-ux/require-repeated-button-context');
    expect(
      await lintSvelte(`{#each items as item (item.id)}<Button srContext="" onclick={edit}>Edit</Button>{/each}`)
    ).toContain('console-ux/require-repeated-button-context');

    expect(
      await lintSvelte(
        `{#each items as item (item.id)}<Button srContext={item.name} onclick={edit}>Edit</Button>{/each}`
      )
    ).toEqual([]);
    expect(
      await lintSvelte(
        `{#each items as item (item.id)}<Button aria-label={\`Edit \${item.name}\`} onclick={edit}>Edit</Button>{/each}`
      )
    ).toEqual([]);
    expect(
      await lintSvelte(
        `{#each items as item (item.id)}<Button aria-labelledby={item.id} onclick={edit}>Edit</Button>{/each}`
      )
    ).toEqual([]);
    expect(
      await lintSvelte(
        `{#each items as item (item.id)}<Button onclick={edit}>Edit<span class="sr-only"> {item.name}</span></Button>{/each}`
      )
    ).toEqual([]);
    expect(
      await lintSvelte(
        `<QueryTable {query} emptyTitle="None" emptyText="Add one.">{#snippet row(item)}<td><Button srContext={item.name} onclick={edit}>Edit</Button></td>{/snippet}</QueryTable>`
      )
    ).toEqual([]);
    expect(
      await lintSvelte(`{#each items as item (item.id)}<Button onclick={edit}>Edit {item.name}</Button>{/each}`)
    ).toEqual([]);
    expect(await lintSvelte(`<Button onclick={edit}>Edit</Button>`)).toEqual([]);
    expect(
      await lintSvelte(
        `<QueryTable {query} emptyTitle="None" emptyText="Add one.">{#snippet emptyAction()}<Button onclick={retry}>Retry</Button>{/snippet}</QueryTable>`
      )
    ).toEqual([]);
  });

  it('flags multi-word static Buttons and repeated anchor links without contextual labels', async () => {
    expect(
      await lintSvelte(
        `<QueryTable {query} emptyTitle="None" emptyText="Add one.">{#snippet row(entry)}<td><Button onclick={edit}>Edit capabilities</Button></td>{/snippet}</QueryTable>`
      )
    ).toContain('console-ux/require-repeated-button-context');
    expect(
      await lintSvelte(
        `{#each items as item (item.id)}<Button onclick={pub}>{item.published ? 'Publish changes' : 'Publish'}</Button>{/each}`
      )
    ).toContain('console-ux/require-repeated-button-context');
    expect(
      await lintSvelte(`{#each requests as request (request.id)}<a href="/requests/{request.id}">View</a>{/each}`)
    ).toContain('console-ux/require-repeated-button-context');
    expect(
      await lintSvelte(
        `<QueryTable {query} emptyTitle="None" emptyText="Add one.">{#snippet row(entry)}<td><a href="/routes/new">Create route</a></td>{/snippet}</QueryTable>`
      )
    ).toContain('console-ux/require-repeated-button-context');
    expect(
      await lintSvelte(
        `{#each items as item (item.id)}<a href="/keys/{item.id}">{canManage ? 'Edit' : 'View'}</a>{/each}`
      )
    ).toContain('console-ux/require-repeated-button-context');
    expect(
      await lintSvelte(
        `{#each items as item (item.id)}<a srContext={item.name} href="/items/{item.id}">View</a>{/each}`
      )
    ).toContain('console-ux/require-repeated-button-context');

    expect(
      await lintSvelte(
        `<QueryTable {query} emptyTitle="None" emptyText="Add one.">{#snippet row(entry)}<td><Button srContext={\`for \${entry.name}\`} onclick={edit}>Edit capabilities</Button></td>{/snippet}</QueryTable>`
      )
    ).toEqual([]);
    expect(
      await lintSvelte(
        `{#each requests as request (request.id)}<a href="/requests/{request.id}" aria-label={\`View request \${request.id}\`}>View</a>{/each}`
      )
    ).toEqual([]);
    expect(
      await lintSvelte(
        `{#each requests as request (request.id)}<a href="/requests/{request.id}" aria-labelledby={request.id}>View</a>{/each}`
      )
    ).toEqual([]);
    expect(
      await lintSvelte(
        `<QueryTable {query} emptyTitle="None" emptyText="Add one.">{#snippet row(entry)}<td><a href="/routes/new">Create route <span class="sr-only">for {entry.name}</span></a></td>{/snippet}</QueryTable>`
      )
    ).toEqual([]);
    expect(
      await lintSvelte(`{#each items as item (item.id)}<a href="/items/{item.id}">{item.name}</a>{/each}`)
    ).toEqual([]);
    expect(
      await lintSvelte(`{#each items as item (item.id)}<a href="/items/{item.id}">View {item.name}</a>{/each}`)
    ).toEqual([]);
    expect(
      await lintSvelte(
        `{#each items as item (item.id)}<span>{item.name}</span>{:else}<Button onclick={add}>Add item</Button>{/each}`
      )
    ).toEqual([]);
    expect(await lintSvelte(`<a href="/routes/new">Create route</a>`)).toEqual([]);
  });

  it('flags unconditional aria-controls pointing to {#if} targets while allowing guarded ternaries and hidden panels', async () => {
    expect(
      await lintSvelte(
        `<script>const panelId = $props.id(); let open = $state(false);</script>
        <button aria-expanded={open} aria-controls={panelId}>Toggle</button>
        {#if open}<div id={panelId}>Panel</div>{/if}`
      )
    ).toContain('console-ux/no-dangling-aria-controls');

    expect(
      await lintSvelte(
        `{#snippet row(item, index)}
          {@const detailId = \`detail-\${index}\`}
          <Button aria-expanded={expanded} aria-controls={detailId}>Show</Button>
        {/snippet}
        {#snippet detail(item, index)}
          {#if expanded}<tr id={\`detail-\${index}\`}><td>Details</td></tr>{/if}
        {/snippet}`
      )
    ).toContain('console-ux/no-dangling-aria-controls');

    expect(
      await lintSvelte(
        `<button aria-expanded={open} aria-controls="panel-1">Toggle</button>
        {#if open}<div id="panel-1">Panel</div>{/if}`
      )
    ).toContain('console-ux/no-dangling-aria-controls');

    expect(
      await lintSvelte(
        `<script>const panelId = $props.id(); let open = $state(false);</script>
        <button aria-expanded={open} aria-controls={open ? panelId : undefined}>Toggle</button>
        {#if open}<div id={panelId}>Panel</div>{/if}`
      )
    ).toEqual([]);

    expect(
      await lintSvelte(
        `<script>const panelId = $props.id(); let open = $state(false);</script>
        <button aria-expanded={open} aria-controls={panelId}>Toggle</button>
        <div id={panelId} hidden={!open}>Panel</div>`
      )
    ).toEqual([]);

    expect(
      await lintSvelte(
        `{#if items.length}
          {@const sectionId = \`\${id}-section\`}
          <button aria-expanded={open} aria-controls={sectionId}>More</button>
          <div id={sectionId} hidden={!open}>Items</div>
        {/if}`
      )
    ).toEqual([]);
  });

  it('flags Remove/Delete buttons inside {#each} that mutate list state without focusHandoff', async () => {
    expect(
      await lintSvelte(`
        <script>
          let items = $state(['a', 'b']);
        </script>
        {#each items as item, i (item)}
          <Button onclick={() => (items = items.filter((_, idx) => idx !== i))}>Remove</Button>
        {/each}
      `)
    ).toContain('console-ux/require-unmount-focus-handoff');

    expect(
      await lintSvelte(`
        <script>
          let items = $state(['a', 'b']);
          function removeItem(index) {
            items = items.filter((_, i) => i !== index);
          }
        </script>
        {#each items as item, i (item)}
          <button type="button" aria-label={\`Delete \${item}\`} onclick={() => removeItem(i)}>×</button>
        {/each}
      `)
    ).toContain('console-ux/require-unmount-focus-handoff');

    expect(
      await lintSvelte(`
        <script>
          let items = $state(['a', 'b']);
          const drop = (index) => {
            items.splice(index, 1);
          };
        </script>
        {#each items as item, i (item)}
          <Button onclick={() => drop(i)}>Delete row</Button>
        {/each}
      `)
    ).toContain('console-ux/require-unmount-focus-handoff');

    // Allowed when importing focusHandoff
    expect(
      await lintSvelte(`
        <script>
          import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
          let items = $state(['a', 'b']);
          function removeItem(index, origin) {
            items = items.filter((_, i) => i !== index);
            void focusAfterRemoval({ index, origin, getItems: () => [] });
          }
        </script>
        {#each items as item, i (item)}
          <Button srContext={item} onclick={(event) => removeItem(i, event.currentTarget)}>Remove</Button>
        {/each}
      `)
    ).toEqual([]);

    // Allowed for static buttons outside {#each}
    expect(
      await lintSvelte(`
        <script>
          let items = $state(['a', 'b']);
        </script>
        <Button onclick={() => (items = items.filter(Boolean))}>Remove empty</Button>
      `)
    ).toEqual([]);

    // Allowed when opening a confirm dialog instead of mutating local list state
    expect(
      await lintSvelte(`
        <script>
          let pending = $state(null);
          function confirmDelete(item) {
            pending = item;
          }
        </script>
        {#each items as item (item.id)}
          <Button srContext={item.id} onclick={() => confirmDelete(item)}>Delete</Button>
        {/each}
      `)
    ).toEqual([]);
  });

  it('flags HTML title tooltips on non-interactive elements while allowing interactive elements and Svelte components', async () => {
    expect(await lintSvelte(`<span title="Full ID">short</span>`)).toContain('console-ux/no-noninteractive-title');
    expect(await lintSvelte(`<code title={digest}>{short}</code>`)).toContain('console-ux/no-noninteractive-title');
    expect(await lintSvelte(`<small title="Delivery not guaranteed">Capture queued</small>`)).toContain(
      'console-ux/no-noninteractive-title'
    );
    expect(await lintSvelte(`<p title={description}>{description}</p>`)).toContain(
      'console-ux/no-noninteractive-title'
    );
    expect(await lintSvelte(`<td title={event.action}>Create</td>`)).toContain('console-ux/no-noninteractive-title');

    expect(await lintSvelte(`<button type="button" aria-label="Copy" title="Copy">x</button>`)).toEqual([]);
    expect(await lintSvelte(`<a href="/requests/1" title="my-route">my-route</a>`)).toEqual([]);
    expect(await lintSvelte(`<input aria-label="Route" title="my-route" />`)).toEqual([]);
    expect(await lintSvelte(`<EmptyState title="No items">Add one to begin.</EmptyState>`)).toEqual([]);
    expect(await lintSvelte(`<span title={undefined}>plain</span>`)).toEqual([]);
  });

  it('flags FormField wrapping a required control without passing required on FormField', async () => {
    expect(
      await lintSvelte(`
        <FormField label="Project">
          {#snippet control(attributes)}
            <EntityPicker {...attributes} required />
          {/snippet}
        </FormField>
      `)
    ).toContain('console-ux/require-form-field-required');

    expect(
      await lintSvelte(`
        <FormField label="Credential">
          {#snippet control(attributes)}
            <input {...attributes} required={!editing} />
          {/snippet}
        </FormField>
      `)
    ).toContain('console-ux/require-form-field-required');

    expect(
      await lintSvelte(`
        <FormField label="JSON">
          {#snippet control(attributes)}
            <textarea {...attributes} {required}></textarea>
          {/snippet}
        </FormField>
      `)
    ).toContain('console-ux/require-form-field-required');

    // Allowed when FormField itself declares required
    expect(
      await lintSvelte(`
        <FormField label="Project" required>
          {#snippet control(attributes)}
            <EntityPicker {...attributes} />
          {/snippet}
        </FormField>
      `)
    ).toEqual([]);

    expect(
      await lintSvelte(`
        <FormField label="Credential" required={!editing}>
          {#snippet control(attributes)}
            <input {...attributes} required={!editing} />
          {/snippet}
        </FormField>
      `)
    ).toEqual([]);

    // Allowed when child control is optional or explicitly required={false}
    expect(
      await lintSvelte(`
        <FormField label="Notes">
          {#snippet control(attributes)}
            <input {...attributes} required={false} />
          {/snippet}
        </FormField>
      `)
    ).toEqual([]);
  });

  it('flags banned internal backend jargon in Svelte template copy while allowing plain language and script identifiers', async () => {
    expect(await lintSvelte(`<p>Activated in runtime generation 12.</p>`)).toContain('console-ux/no-backend-jargon');
    expect(await lintSvelte(`<p>You do not have <code>read_payloads</code> permission.</p>`)).toContain(
      'console-ux/no-backend-jargon'
    );
    expect(
      await lintSvelte(`<small>Keeps native vector bytes with <code>raw-vector-storage/1</code>.</small>`)
    ).toContain('console-ux/no-backend-jargon');
    expect(await lintSvelte(`<Button>Inspect immutable revision</Button>`)).toContain('console-ux/no-backend-jargon');
    expect(
      await lintSvelte(`<QueryTable {query} emptyTitle="None" emptyText="Publish the first immutable revision." />`)
    ).toContain('console-ux/no-backend-jargon');
    expect(await lintSvelte(`<p>{'Published in runtime generation'}</p>`)).toContain('console-ux/no-backend-jargon');
    expect(
      await lintSvelte(`<BulkActionBar label="Selected" note="Bulk changes apply in one authority update." />`)
    ).toContain('console-ux/no-backend-jargon');
    expect(await lintSvelte(`<p>The latest reconciliation pass failed.</p>`)).toContain('console-ux/no-backend-jargon');
    expect(await lintSvelte(`<Callout title="Reconciliation error">Failed.</Callout>`)).toContain(
      'console-ux/no-backend-jargon'
    );
    expect(
      await lintSvelte(`<QueryTable {query} emptyTitle="None" emptyText="Execution debits appear here." />`)
    ).toContain('console-ux/no-backend-jargon');
    expect(await lintSvelte(`<p>Review provisional exposure before raising limits.</p>`)).toContain(
      'console-ux/no-backend-jargon'
    );
    expect(await lintSvelte(`<th>Bound violation</th>`)).toContain('console-ux/no-backend-jargon');
    expect(await lintSvelte(`<dt>OLP job</dt>`)).toContain('console-ux/no-backend-jargon');

    // Allowed: plain operator language and script-level identifiers/contracts
    expect(
      await lintSvelte(`
        <script>
          const scopeLabels = { read_payloads: 'Read captured request payloads' };
          const header = 'raw-vector-storage/1';
        </script>
        <p>You need the "Read captured request payloads" permission to inspect captured payload content.</p>
        <small>Preserves raw native embedding vectors.</small>
        <Button>Inspect revision</Button>
      `)
    ).toEqual([]);
  });

  it('flags QueryTable paired with a filter form when filtering and resultStatus are omitted', async () => {
    expect(
      await lintSvelte(`
        <form class="filter-bar filters" aria-label="Job filters" onsubmit={apply}>
          <InputField label="Route" bind:value={route} />
          <FormActions submit="Apply filters" onCancel={clear} cancelLabel="Clear" />
        </form>
        <QueryTable {query} rows={items} emptyText="No matching jobs." />
      `)
    ).toContain('console-ux/require-filtered-table-status');

    expect(
      await lintSvelte(`
        <form class="filter-bar" onsubmit={apply}>
          <InputField label="Key" bind:value={key} />
          <Button type="submit">Filter</Button>
        </form>
        <QueryTable {query} rows={items} emptyText="No matching rows." />
      `)
    ).toContain('console-ux/require-filtered-table-status');

    expect(
      await lintSvelte(`
        <form class="filter-bar" onsubmit={apply}>
          <InputField label="Search" type="search" bind:value={q} />
        </form>
        <QueryTable {query} rows={items} emptyText="No matching rows." />
      `)
    ).toContain('console-ux/require-filtered-table-status');

    // Allowed when filtering or resultStatus is passed
    expect(
      await lintSvelte(`
        <form class="filter-bar filters" aria-label="Job filters" onsubmit={apply}>
          <InputField label="Route" bind:value={route} />
          <FormActions submit="Apply filters" onCancel={clear} cancelLabel="Clear" />
        </form>
        <QueryTable {query} rows={items} filtering={Boolean(route)} emptyText="No matching jobs." />
      `)
    ).toEqual([]);

    expect(
      await lintSvelte(`
        <form class="filter-bar" onsubmit={apply}>
          <InputField label="Key" bind:value={key} />
          <Button type="submit">Filter</Button>
        </form>
        <QueryTable {query} rows={items} resultStatus="2 items" emptyText="No matching rows." />
      `)
    ).toEqual([]);

    // Allowed for static non-filtered tables and non-filter forms
    expect(await lintSvelte(`<QueryTable {query} rows={items} emptyText="Create an item to get started." />`)).toEqual(
      []
    );

    expect(
      await lintSvelte(`
        <QueryTable {query} rows={members} emptyText="Add team members below." />
        <form class="filter-bar add" aria-label="Add a member" onsubmit={add}>
          <SelectField label="Person" bind:value={userId} />
          <Button type="submit">Add member</Button>
        </form>
      `)
    ).toEqual([]);
  });

  it('flags direct navigator.clipboard.writeText calls outside CopyButton.svelte', async () => {
    expect(
      await lintSvelte(`
        <script>
          async function copyLink(url) {
            await navigator.clipboard.writeText(url);
          }
        </script>
      `)
    ).toContain('console-ux/no-direct-clipboard-write');

    expect(
      await lintSvelte(`
        <script>
          async function copyLink(url) {
            await window.navigator.clipboard?.writeText(url);
          }
        </script>
      `)
    ).toContain('console-ux/no-direct-clipboard-write');

    // Allowed inside CopyButton.svelte
    expect(
      await lintSvelte(
        `
          <script>
            async function copy(value) {
              await navigator.clipboard.writeText(value);
            }
          </script>
        `,
        'src/lib/components/CopyButton.svelte'
      )
    ).toEqual([]);
  });
});
