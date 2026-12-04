import { goto } from '$app/navigation';
import { resolve } from '$app/paths';
import { page, type ReadonlyURLSearchParams } from '$app/state';
import type { Path } from '$app/types';

export type ListUrlSpec<State extends object> = {
  path: Path;
  state: (search: ReadonlyURLSearchParams) => State;
  search: (search: ReadonlyURLSearchParams) => string | null;
};

export function syncListWithUrl<State extends object>(
  listState: State,
  spec: ListUrlSpec<State>,
  options: { detail?: () => string; onChange?: () => void } = {}
) {
  let previousSearch = page.url.search;
  $effect(() => {
    const search = page.url.search;
    const normalized = spec.search(page.url.searchParams);
    if (normalized !== null) {
      const suffix = normalized ? `?${normalized}` : '';
      if (search !== suffix) {
        void goto(
          resolve(`${spec.path}${options.detail?.() ?? ''}${suffix}` as Path),
          { replace: true, reset: false }
        );
      }
    }
    if (search !== previousSearch) {
      previousSearch = search;
      Object.assign(listState, spec.state(page.url.searchParams));
      options.onChange?.();
    }
  });
}

export function applyListSearch<State extends object>(
  listState: State,
  spec: ListUrlSpec<State>,
  search: string
) {
  if (search === page.url.searchParams.toString()) {
    Object.assign(listState, spec.state(page.url.searchParams));
  } else {
    void goto(resolve(`${spec.path}${search ? `?${search}` : ''}` as Path), {
      reset: false
    });
  }
}
