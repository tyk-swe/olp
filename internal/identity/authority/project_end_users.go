package authority

import (
	"maps"
	"reflect"
)

// ProjectEndUserEntry holds the compiled runtime policy for one end-user digest
// in a project's end-user registry.
type ProjectEndUserEntry struct {
	Limits    AdmissionLimits
	HasLimits bool
	Blocked   bool
}

// ProjectEndUsers is an immutable, project-scoped lookup table shared across
// all API keys and workload bindings belonging to the same project.
type ProjectEndUsers struct {
	entries map[string]ProjectEndUserEntry
	active  bool
}

// NewProjectEndUsers wraps a pre-resolved digest map in an immutable registry.
// Returns nil when entries is empty so callers can treat nil as inactive.
func NewProjectEndUsers(entries map[string]ProjectEndUserEntry) *ProjectEndUsers {
	if len(entries) == 0 {
		return nil
	}
	return &ProjectEndUsers{entries: entries, active: true}
}

// NewScopedProjectEndUsers wraps at most one pre-resolved end-user entry while
// preserving whether the project's end-user registry is active.
// Returns nil when the registry is inactive and no entry is present.
func NewScopedProjectEndUsers(active bool, digest string, entry *ProjectEndUserEntry) *ProjectEndUsers {
	if digest != "" && entry != nil {
		return &ProjectEndUsers{
			entries: map[string]ProjectEndUserEntry{digest: *entry},
			active:  true,
		}
	}
	if !active {
		return nil
	}
	return &ProjectEndUsers{active: true}
}

// Active reports whether the registry contains any end-user records.
func (r *ProjectEndUsers) Active() bool {
	return r != nil && (r.active || len(r.entries) > 0)
}

// Len returns the number of registered end-user records.
func (r *ProjectEndUsers) Len() int {
	if r == nil {
		return 0
	}
	return len(r.entries)
}

// Blocks reports whether digest is explicitly blocked in the project registry.
func (r *ProjectEndUsers) Blocks(digest string) bool {
	if r == nil || digest == "" {
		return false
	}
	return r.entries[digest].Blocked
}

// Lookup returns the resolved admission limits for digest when the registry
// record specifies a named tier or custom limit overrides.
func (r *ProjectEndUsers) Lookup(digest string) (AdmissionLimits, bool) {
	if r == nil || digest == "" {
		return AdmissionLimits{}, false
	}
	entry, ok := r.entries[digest]
	if !ok || !entry.HasLimits {
		return AdmissionLimits{}, false
	}
	return entry.Limits, true
}

// HasLimitedEntries reports whether any registered end user enforces a rate,
// token, concurrency, or cost limit.
func (r *ProjectEndUsers) HasLimitedEntries() bool {
	if r == nil {
		return false
	}
	for _, entry := range r.entries {
		if entry.HasLimits && entry.Limits.Limited() {
			return true
		}
	}
	return false
}

func (r *ProjectEndUsers) entry(digest string) (ProjectEndUserEntry, bool) {
	if r == nil || digest == "" {
		return ProjectEndUserEntry{}, false
	}
	entry, ok := r.entries[digest]
	return entry, ok
}

func projectEndUserEntryEqual(a, b ProjectEndUserEntry) bool {
	return a.Blocked == b.Blocked && a.HasLimits == b.HasLimits && reflect.DeepEqual(a.Limits, b.Limits)
}

// Equal reports whether two registries contain identical entries.
func (r *ProjectEndUsers) Equal(other *ProjectEndUsers) bool {
	if r == other {
		return true
	}
	if r == nil || other == nil {
		return false
	}
	if r.Active() != other.Active() || len(r.entries) != len(other.entries) {
		return false
	}
	return maps.EqualFunc(r.entries, other.entries, projectEndUserEntryEqual)
}

// EqualForDigest reports whether two registries have the same activity state
// and identical policy for digest in O(1) time.
func (r *ProjectEndUsers) EqualForDigest(other *ProjectEndUsers, digest string) bool {
	if r == other {
		return true
	}
	if r.Active() != other.Active() {
		return false
	}
	if digest == "" {
		return true
	}
	a, okA := r.entry(digest)
	b, okB := other.entry(digest)
	if okA != okB {
		return false
	}
	if !okA {
		return true
	}
	return projectEndUserEntryEqual(a, b)
}

// CompileProjectEndUserEntry resolves a project end-user record's optional tier
// template and custom limits against the project's limit templates.
func CompileProjectEndUserEntry(templates LimitTemplates, template *string, custom AdmissionLimits, blocked bool) (ProjectEndUserEntry, error) {
	normalized, err := custom.Normalized()
	if err != nil {
		return ProjectEndUserEntry{}, err
	}
	if template == nil {
		return ProjectEndUserEntry{
			Limits:    normalized,
			HasLimits: normalized.Limited(),
			Blocked:   blocked,
		}, nil
	}
	resolved, err := templates.Resolve(template, normalized)
	if err != nil {
		return ProjectEndUserEntry{}, err
	}
	return ProjectEndUserEntry{
		Limits:    resolved,
		HasLimits: true,
		Blocked:   blocked,
	}, nil
}
