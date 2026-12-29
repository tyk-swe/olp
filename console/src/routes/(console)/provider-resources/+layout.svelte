<script lang="ts">
  import type { Snippet } from 'svelte';
  import SectionLayout from '#lib/shell/SectionLayout.svelte';
  import { provideSectionHeaderActions } from '#lib/features/resources/sectionHeader.js';

  let { children }: { children: Snippet } = $props();
  let headerActions = $state<Snippet | undefined>(undefined);

  provideSectionHeaderActions((next) => {
    headerActions = next;
  });
</script>

<SectionLayout actions={headerActions}>
  {@render children()}
</SectionLayout>
