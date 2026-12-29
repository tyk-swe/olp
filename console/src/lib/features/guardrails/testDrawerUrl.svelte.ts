import { SvelteURLSearchParams } from 'svelte/reactivity';
import { goto } from '$app/navigation';
import { resolve } from '$app/paths';
import { page, type ReadonlyURLSearchParams } from '$app/state';
import type { Path } from '$app/types';
import type { TestDrawerMode } from './GuardrailTestDrawer.svelte';

export type GuardrailsTab = 'analytics' | 'attachments' | 'checks' | 'policies';

export function parseTestDrawerMode(searchParams: URLSearchParams | ReadonlyURLSearchParams): TestDrawerMode | null {
  const testParam = searchParams.get('test');
  return testParam === 'preview' || testParam === 'try' ? testParam : null;
}

export function clearTestParamTarget(
  tab: GuardrailsTab,
  searchParams: URLSearchParams | ReadonlyURLSearchParams
): string | null {
  if (!searchParams.has('test')) return null;
  const search = new SvelteURLSearchParams([...searchParams].filter(([key]) => key !== 'test')).toString();
  return `guardrails/${tab}${search ? `?${search}` : ''}`;
}

export function useGuardrailsTestDrawerUrl(tab: GuardrailsTab) {
  const initialTestMode = $derived(parseTestDrawerMode(page.url.searchParams));

  function clearTestParam() {
    const target = clearTestParamTarget(tab, page.url.searchParams);
    if (!target) return;
    void goto(resolve(target as Path), { replace: true, reset: false });
  }

  return {
    get initialTestMode() {
      return initialTestMode;
    },
    clearTestParam
  };
}
