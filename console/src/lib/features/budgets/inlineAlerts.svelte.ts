import { createQuery } from '@tanstack/svelte-query';
import { notificationQueries, type Rule } from '#lib/features/notifications/api.js';
import { canChangeNotification } from '#lib/features/notifications/presentation.js';
import { holds } from '#lib/session/authorization.js';
import { useRole } from '#lib/session/useRole.svelte.js';
import {
  availableDestinations,
  inlineAlertRows,
  inlineAlertsChanged,
  matchingThresholdRules,
  validateInlineAlerts,
  type BudgetSubjectKind,
  type InlineAlertRow,
  type InlineAlertRowError,
  type InlineAlertsPlan,
  type SyncInlineAlertsResult
} from './inlineAlerts.js';

export interface UseInlineAlertsOptions {
  readonly subjectKind: () => BudgetSubjectKind;
  readonly subjectId: () => string;
  readonly projectId: () => string | null;
  readonly canManage: () => boolean;
  readonly isCreate?: () => boolean;
  readonly requireSubjectId?: () => boolean;
}

function ruleSignature(subjectId: string, rules: readonly Rule[]): string {
  return `${subjectId}:${rules.map((rule) => `${rule.id}:${rule.etag}`).join('|')}`;
}

export function useInlineAlerts(options: UseInlineAlertsOptions) {
  const access = useRole();

  const subjectKind = $derived(options.subjectKind());
  const subjectId = $derived(options.subjectId());
  const projectId = $derived(options.projectId());
  const isCreate = $derived(options.isCreate?.() ?? false);
  const requireSubjectId = $derived(options.requireSubjectId?.() ?? false);
  const subjectReady = $derived(!requireSubjectId || Boolean(subjectId));

  const canRead = $derived(
    access.allows('GET /api/v1/notifications/rules') && access.allows('GET /api/v1/notifications/destinations')
  );
  const canManageNotifications = $derived(access.allows('POST /api/v1/notifications/rules'));
  const installationWide = $derived(holds(access.user, 'settings'));
  const canEdit = $derived(
    options.canManage() &&
      canChangeNotification(projectId, { project: canManageNotifications, installation: installationWide })
  );

  const rulesQuery = createQuery(() => ({
    ...notificationQueries.rules(),
    enabled: canRead && !isCreate && Boolean(subjectId),
    notifyOnChangeProps: 'all'
  }));
  const destinationsQuery = createQuery(() => ({
    ...notificationQueries.destinations(),
    enabled: canRead && subjectReady,
    notifyOnChangeProps: 'all'
  }));

  const matchedRules = $derived(
    !isCreate && subjectId ? matchingThresholdRules(rulesQuery.data ?? [], subjectKind, subjectId) : []
  );
  const scopedDestinations = $derived(availableDestinations(destinationsQuery.data ?? [], projectId));

  const loading = $derived(
    !isCreate ? rulesQuery.isPending || destinationsQuery.isPending : destinationsQuery.isPending
  );
  const unavailable = $derived(!isCreate ? rulesQuery.isError || destinationsQuery.isError : destinationsQuery.isError);
  const loadError = $derived(rulesQuery.isError ? rulesQuery.error : destinationsQuery.error);
  const retrying = $derived(rulesQuery.isFetching || destinationsQuery.isFetching);

  let rows = $state<InlineAlertRow[]>([]);
  let rowErrors = $state<Record<string, InlineAlertRowError>>({});
  let error = $state('');
  let signature = $state('');
  let savedRowsKey = $state<string | null>(null);

  const currentRowsKey = $derived(
    rows
      .map((row) => `${row.ruleId ?? ''}:${row.window_kind}:${row.threshold_percent.trim()}:${row.destination_id}`)
      .join('|')
  );
  const shouldSync = $derived(canEdit && canRead && subjectReady && inlineAlertsChanged(matchedRules, rows));
  const dirty = $derived(shouldSync && currentRowsKey !== savedRowsKey);

  $effect(() => {
    if (isCreate || !subjectId || !rulesQuery.isSuccess) return;
    const nextSignature = ruleSignature(subjectId, matchedRules);
    if (nextSignature === signature) return;
    const switchedSubject = Boolean(signature) && !signature.startsWith(`${subjectId}:`);
    const initialEmpty = !signature && rows.length === 0;
    const awaitingSavedRefresh = savedRowsKey !== null && currentRowsKey === savedRowsKey;
    if (switchedSubject || initialEmpty || awaitingSavedRefresh || !inlineAlertsChanged(matchedRules, rows)) {
      rows = inlineAlertRows(matchedRules);
      rowErrors = {};
      error = '';
      signature = nextSignature;
      savedRowsKey = null;
    }
  });

  $effect(() => {
    if (!isCreate || !destinationsQuery.data || !rows.length) return;
    const validIds = scopedDestinations.map((destination) => destination.id);
    if (rows.some((row) => row.destination_id && !validIds.includes(row.destination_id))) {
      rows = rows.map((row) =>
        row.destination_id && !validIds.includes(row.destination_id)
          ? { ...row, destination_id: validIds[0] ?? '' }
          : row
      );
    }
  });

  function clearErrors() {
    rowErrors = {};
    error = '';
  }

  function validate(): boolean {
    if (!shouldSync) return true;
    const check = validateInlineAlerts(rows);
    if (!check.ok) {
      rowErrors = check.rowErrors;
      error = check.summary;
      return false;
    }
    return true;
  }

  function reconcile(result: SyncInlineAlertsResult, summary?: string) {
    rows = result.reconciledRows;
    rowErrors = result.rowErrors;
    if (summary !== undefined) error = summary;
  }

  function buildPlan(): InlineAlertsPlan | null {
    if (!shouldSync) return null;
    return { initialRules: matchedRules, rows: $state.snapshot(rows), reconcile: (result) => reconcile(result) };
  }

  function markSaved() {
    savedRowsKey = currentRowsKey;
  }

  async function retry() {
    const refetches: Promise<unknown>[] = [];
    if (rulesQuery.isError) refetches.push(rulesQuery.refetch());
    if (destinationsQuery.isError) refetches.push(destinationsQuery.refetch());
    if (refetches.length === 0) {
      if (!isCreate && subjectId) refetches.push(rulesQuery.refetch());
      if (subjectReady) refetches.push(destinationsQuery.refetch());
    }
    await Promise.all(refetches);
  }

  async function reload() {
    clearErrors();
    if (!canRead || !subjectReady) return;
    if (isCreate || !subjectId) {
      await destinationsQuery.refetch();
      return;
    }
    const [rulesResult] = await Promise.all([rulesQuery.refetch(), destinationsQuery.refetch()]);
    if (rulesResult.isSuccess) {
      const nextRules = matchingThresholdRules(rulesResult.data, subjectKind, subjectId);
      rows = inlineAlertRows(nextRules);
      signature = ruleSignature(subjectId, nextRules);
      savedRowsKey = null;
    }
  }

  return {
    get rows() {
      return rows;
    },
    set rows(value: InlineAlertRow[]) {
      rows = value;
    },
    get rowErrors() {
      return rowErrors;
    },
    get error() {
      return error;
    },
    get canRead() {
      return canRead;
    },
    get canEdit() {
      return canEdit;
    },
    get matchedRules() {
      return matchedRules;
    },
    get scopedDestinations() {
      return scopedDestinations;
    },
    get loading() {
      return loading;
    },
    get unavailable() {
      return unavailable;
    },
    get loadError() {
      return loadError;
    },
    get retrying() {
      return retrying;
    },
    get dirty() {
      return dirty;
    },
    get shouldSync() {
      return shouldSync;
    },
    clearErrors,
    validate,
    buildPlan,
    reconcile,
    markSaved,
    retry,
    reload
  };
}

export type InlineAlertsController = ReturnType<typeof useInlineAlerts>;
