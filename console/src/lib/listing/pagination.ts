import { createContext } from 'svelte';

export type CursorHistory = {
  cursor: string | undefined;
  history: Array<string | undefined>;
};

export function emptyCursorHistory(): CursorHistory {
  return { cursor: undefined, history: [] };
}

function pushCursor(state: CursorHistory, next: string) {
  state.history = [...state.history, state.cursor];
  state.cursor = next;
}

function popCursor(state: CursorHistory) {
  state.cursor = state.history.at(-1);
  state.history = state.history.slice(0, -1);
}

export function resetCursor(state: CursorHistory) {
  state.cursor = undefined;
  state.history = [];
}

export function listState<T extends object>(empty: () => T) {
  const [get, set] = createContext<T>();
  return { get, set, empty };
}

export type FilteredListState<Form, Query> = CursorHistory &
  Form & { applied: Query };

export type FilteredListSpec<Form extends object, Query> = {
  emptyForm: () => Form;
  toQuery: (form: Form) => Query;
};

export function filteredListState<Form extends object, Query>(
  spec: FilteredListSpec<Form, Query>
) {
  const [get, set] = createContext<FilteredListState<Form, Query>>();
  const empty = (): FilteredListState<Form, Query> => ({
    ...emptyCursorHistory(),
    ...spec.emptyForm(),
    applied: spec.toQuery(spec.emptyForm())
  });
  return { get, set, empty };
}

export function cursorPaginationProps(
  state: CursorHistory,
  next: string | null | undefined,
  onPageChange?: () => void
) {
  return {
    page: state.history.length + 1,
    hasPrevious: state.history.length > 0,
    hasNext: Boolean(next),
    onPrevious: () => {
      if (state.history.length === 0) return;
      popCursor(state);
      onPageChange?.();
    },
    onNext: () => {
      if (!next) return;
      pushCursor(state, next);
      onPageChange?.();
    }
  };
}
