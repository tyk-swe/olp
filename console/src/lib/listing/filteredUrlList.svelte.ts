import { createContext } from 'svelte';
import { goto } from '$app/navigation';
import { resolve } from '$app/paths';
import { page, type ReadonlyURLSearchParams } from '$app/state';
import type { Path } from '$app/types';
import { formTimeValue, querySearch, readForm } from './filters.js';
import { emptyCursorHistory, type FilteredListState } from './pagination.js';

type StringForm = Record<string, string>;
type QueryValues = Record<string, string | number | boolean | undefined>;

type FilteredUrlListSpec<Form, Query> = {
  path: Path;
  timeFields: readonly (keyof Form)[];
  toQuery: (form: Form, applied?: Query) => Query;
  problem: (form: Form, fromUrl: boolean, applied?: Query) => string | null;
};

export function filteredUrlList<Form extends StringForm, Query extends QueryValues>(
  spec: FilteredUrlListSpec<Form, Query> & { params: { readonly [Key in keyof Form]: string } }
) {
  return customFilteredUrlList<Form, Query>({
    ...spec,
    read: (search) => readForm<Form>(search, spec.params),
    search: (applied) => querySearch(applied, Object.values(spec.params))
  });
}

export function customFilteredUrlList<Form extends object, Query>(
  spec: FilteredUrlListSpec<Form, Query> & {
    read: (search: ReadonlyURLSearchParams) => Form;
    search: (applied: Query) => string;
  }
) {
  type State = FilteredListState<Form, Query>;
  const [get, set] = createContext<State>();
  const { read, search } = spec;
  const fromUrl = (search: ReadonlyURLSearchParams): State => {
    const form = read(search);
    const times = Object.fromEntries(
      spec.timeFields.map((field) => [field, formTimeValue(String(form[field]))])
    ) as Partial<Form>;
    return { ...emptyCursorHistory(), ...form, applied: spec.toQuery(form), ...times };
  };
  const url = {
    path: spec.path,
    state: fromUrl,
    search: (params: ReadonlyURLSearchParams) => {
      const form = read(params);
      return spec.problem(form, true) ? null : search(spec.toQuery(form));
    }
  };

  // Keep the draft and pagination in the layout when a detail page shares its list.
  function init(detail?: () => string) {
    const list = $state(fromUrl(page.url.searchParams));
    let previous = page.url.search;
    $effect(() => {
      const current = page.url.search;
      const normalized = url.search(page.url.searchParams);
      if (normalized !== null) {
        const suffix = normalized ? `?${normalized}` : '';
        if (current !== suffix)
          void goto(resolve(`${spec.path}${detail?.() ?? ''}${suffix}` as Path), { replace: true, reset: false });
      }
      if (current !== previous) {
        previous = current;
        Object.assign(list, fromUrl(page.url.searchParams));
      }
    });
    return set(list);
  }

  function useFilters(getState: () => State) {
    const form = $derived(read(page.url.searchParams));
    const applied = $derived(spec.toQuery(form));
    const urlProblem = $derived(spec.problem(form, true));
    let validation = $state<string | null>(null);
    $effect(() => {
      void page.url.search;
      validation = null;
    });

    function validate() {
      const list = getState();
      validation = spec.problem(list, false, list.applied);
      return validation ? null : spec.toQuery(list, list.applied);
    }

    function applySearch(next: string) {
      validation = null;
      if (next === page.url.searchParams.toString()) {
        Object.assign(getState(), fromUrl(page.url.searchParams));
      } else {
        void goto(resolve(`${spec.path}${next ? `?${next}` : ''}` as Path), { reset: false });
      }
    }

    return {
      get applied() {
        return applied;
      },
      get cursor() {
        // Navigation can change the URL before the layout resets its cursor.
        const list = getState();
        return search(applied) === search(list.applied) ? list.cursor : undefined;
      },
      get urlProblem() {
        return urlProblem;
      },
      get problem() {
        return validation ?? urlProblem;
      },
      validate,
      applySearch,
      apply(event?: SubmitEvent) {
        event?.preventDefault();
        const query = validate();
        if (query) applySearch(search(query));
      },
      reset(next = '') {
        validation = null;
        applySearch(next);
      }
    };
  }
  return { list: { get, init, useFilters }, search, url };
}
