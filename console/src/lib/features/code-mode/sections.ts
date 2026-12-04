export type CodeManagementKind = 'accounts' | 'pools' | 'routes' | 'budgets';

export type CodeDiagnosticsKind =
  'bindings' | 'attempts' | 'refusals' | 'token-windows';

export const managementSections: Record<
  CodeManagementKind,
  { label: string; title: string; noun: string; empty: string }
> = {
  accounts: {
    label: 'Accounts',
    title: 'Subscription accounts',
    noun: 'account',
    empty: 'accounts'
  },
  pools: {
    label: 'Pools',
    title: 'Account pools',
    noun: 'pool',
    empty: 'pools'
  },
  routes: {
    label: 'Routes',
    title: 'Routes',
    noun: 'route',
    empty: 'routes'
  },
  budgets: {
    label: 'Token budgets',
    title: 'Token budgets',
    noun: 'budget',
    empty: 'budgets'
  }
};

type DiagnosticFilters = {
  route: boolean;
  key: boolean;
  account: boolean;
  binding: boolean;
  endUser: boolean;
};

function filters(
  overrides: Partial<DiagnosticFilters> = {}
): DiagnosticFilters {
  return {
    route: true,
    key: true,
    account: false,
    binding: false,
    endUser: false,
    ...overrides
  };
}

export const diagnosticSections: Record<
  CodeDiagnosticsKind,
  { label: string; title: string; empty: string; filters: DiagnosticFilters }
> = {
  bindings: {
    label: 'Conversation trees',
    title: 'Conversation trees',
    empty: 'bindings',
    filters: filters({ account: true })
  },
  attempts: {
    label: 'Attempts',
    title: 'Generation attempts',
    empty: 'attempts',
    filters: filters({ account: true, binding: true, endUser: true })
  },
  refusals: {
    label: 'Refusals',
    title: 'Admission refusals',
    empty: 'refusals',
    filters: filters({ endUser: true })
  },
  'token-windows': {
    label: 'Token windows',
    title: 'Token windows',
    empty: 'token windows',
    filters: filters({ route: false, key: false })
  }
};

export const emptyFilterForm = {
  attempt: '',
  route: '',
  key: '',
  account: '',
  binding: '',
  endUser: ''
};
