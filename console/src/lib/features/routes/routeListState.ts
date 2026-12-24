import { emptyCursorHistory, listState, type CursorHistory } from '#lib/listing/pagination.js';

export type RouteStatusFilter = 'all' | 'active' | 'retired';

export type RouteListState = {
  draft: CursorHistory;
  route: CursorHistory;
  search: string;
  status: RouteStatusFilter;
  project: string;
};

export const routeList = listState<RouteListState>(() => ({
  draft: emptyCursorHistory(),
  route: emptyCursorHistory(),
  search: '',
  status: 'all',
  project: 'all'
}));
