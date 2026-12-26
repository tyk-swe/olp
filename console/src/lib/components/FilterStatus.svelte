<script lang="ts">
  import { untrack } from 'svelte';
  import { formatFilterStatus, type ItemLabel } from '#lib/listing/filterStatus.js';
  import { SEARCH_DEBOUNCE_MS } from '#lib/listing/search.svelte.js';

  let {
    count,
    filtering,
    itemLabel,
    paginated = false,
    emptyMessage,
    pending = false,
    debounceMs = SEARCH_DEBOUNCE_MS,
    filterKey
  }: {
    count: number;
    filtering: boolean;
    itemLabel?: ItemLabel;
    paginated?: boolean;
    emptyMessage?: string;
    pending?: boolean;
    debounceMs?: number;
    filterKey?: string;
  } = $props();

  let hasFiltered = $state(false);
  let announced = $state('');

  $effect(() => {
    const isFiltering = filtering;
    const isPending = pending;
    const currentCount = count;
    const currentItemLabel = itemLabel;
    const isPaginated = paginated;
    const currentEmptyMessage = emptyMessage;
    const delay = debounceMs;
    void filterKey;

    if (isFiltering && !untrack(() => hasFiltered)) {
      hasFiltered = true;
    }

    const active = isFiltering || untrack(() => hasFiltered);
    if (!active || isPending) {
      announced = '';
      return;
    }

    const next = formatFilterStatus({
      count: currentCount,
      filtering: isFiltering,
      itemLabel: currentItemLabel,
      paginated: isPaginated,
      emptyMessage: currentEmptyMessage
    });

    if (delay <= 0) {
      announced = next;
      return;
    }

    announced = '';
    const timer = setTimeout(() => {
      announced = next;
    }, delay);

    return () => clearTimeout(timer);
  });
</script>

<p class="sr-only" role="status" aria-atomic="true">{announced}</p>
