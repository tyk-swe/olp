package promotion

import (
	"cmp"
	"slices"

	"github.com/tyk-swe/olp/internal/access/contract"
)

type Item struct {
	Kind   contract.ConfigurationPlanItemKind
	Key    string
	Action contract.ConfigurationPlanItemAction
	Detail string
}

type ConflictError struct{ Item }

func (e ConflictError) Error() string { return e.Detail }

func Conflict(kind contract.ConfigurationPlanItemKind, key, detail string) Item {
	return Item{Kind: kind, Key: key, Action: contract.ConfigurationPlanItemActionConflict, Detail: detail}
}

func Blocker(kind contract.ConfigurationPlanItemKind, key, detail string) Item {
	return Item{Kind: kind, Key: key, Action: contract.ConfigurationPlanItemActionBlocker, Detail: detail}
}

func Result(digest string, items []Item) contract.ConfigurationPlanResponse {
	sorted := slices.SortedFunc(slices.Values(items), func(a, b Item) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Key, b.Key), cmp.Compare(a.Action, b.Action), cmp.Compare(a.Detail, b.Detail))
	})
	actions := []contract.ConfigurationPlanItem{}
	conflicts := []contract.ConfigurationPlanItem{}
	blockers := []contract.ConfigurationPlanItem{}
	for _, item := range sorted {
		entry := contract.ConfigurationPlanItem{Kind: item.Kind, Key: item.Key, Action: item.Action, Detail: item.Detail}
		switch item.Action {
		case contract.ConfigurationPlanItemActionConflict:
			conflicts = append(conflicts, entry)
		case contract.ConfigurationPlanItemActionBlocker:
			blockers = append(blockers, entry)
		default:
			actions = append(actions, entry)
		}
	}
	return contract.ConfigurationPlanResponse{
		Digest:    digest,
		Actions:   actions,
		Conflicts: conflicts,
		Blockers:  blockers,
	}
}
