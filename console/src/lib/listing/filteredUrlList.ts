import type { ReadonlyURLSearchParams } from '$app/state';
import { formTimeValue, querySearch, readForm } from './filters.js';
import { filteredListState, type FilteredListState } from './pagination.js';
import type { ListUrlSpec } from './urlSync.svelte.js';

type StringForm = Record<string, string>;
type QueryValues = Record<string, string | number | undefined>;

type FilteredUrlListSpec<Form extends StringForm, Query> = {
  path: ListUrlSpec<FilteredListState<Form, Query>>['path'];
  params: { readonly [Key in keyof Form]: string };
  timeFields: readonly (keyof Form)[];
  toQuery: (form: Form, applied?: Query) => Query;
  problem: (form: Form, fromUrl: boolean, applied?: Query) => string | null;
};

export function filteredUrlList<Form extends StringForm, Query extends QueryValues>(
  spec: FilteredUrlListSpec<Form, Query>
) {
  const emptyForm = (): Form => Object.fromEntries(Object.keys(spec.params).map((field) => [field, ''])) as Form;
  const read = (search: ReadonlyURLSearchParams): Form => readForm<Form>(search, spec.params);
  const list = filteredListState({ emptyForm, toQuery: spec.toQuery });
  const state = (search: ReadonlyURLSearchParams): FilteredListState<Form, Query> => {
    const form = read(search);
    const times = Object.fromEntries(
      spec.timeFields.map((field) => [field, formTimeValue(form[field])])
    ) as Partial<Form>;
    return { ...list.empty(), ...form, applied: spec.toQuery(form), ...times };
  };
  const search = (applied: Query): string => querySearch(applied, Object.values(spec.params));
  const url: ListUrlSpec<FilteredListState<Form, Query>> = {
    path: spec.path,
    state,
    search: (params) => {
      const form = read(params);
      return spec.problem(form, true) ? null : search(spec.toQuery(form));
    }
  };
  return { list, readForm: read, state, search, url };
}
