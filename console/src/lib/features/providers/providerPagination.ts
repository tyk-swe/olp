import {
  emptyCursorHistory,
  listState,
  type CursorHistory
} from '#lib/listing/pagination.js';

export type ProviderListState = CursorHistory & {
  search: string;
  applied: string;
};

export const providerList = listState<ProviderListState>(() => ({
  ...emptyCursorHistory(),
  search: '',
  applied: ''
}));
