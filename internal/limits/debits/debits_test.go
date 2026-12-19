package debits

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/scripts"
)

const (
	testID  = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50607"
	otherID = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50608"
)

func intent(kind Kind) Intent {
	return Intent{
		ID: testID, APIKeyID: testID, ProjectID: testID, ClaimID: testID, Kind: kind, Currency: "USD",
		CostBound: "1", ChargeBound: "1", PreparedUntil: time.Now().Add(time.Minute),
		Affinity: Affinity{ReleaseID: testID, RevisionID: testID},
	}
}

func unreachablePool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), "postgres://olp:olp@127.0.0.1:1/olp?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestResolutionEvidenceIdentity(t *testing.T) {
	a, b := make([]byte, 32), make([]byte, 32)
	b[0] = 1
	one, err := resolutionDigest([][]byte{a, b})
	if err != nil {
		t.Fatal(err)
	}
	two, err := resolutionDigest([][]byte{b, a})
	if err != nil || !bytes.Equal(one, two) {
		t.Fatal("resolution identity depends on ordering")
	}
	if _, err = resolutionDigest([][]byte{a, a}); err == nil {
		t.Fatal("duplicate resolution accepted")
	}
	if _, err = resolutionDigest([][]byte{[]byte("runtime body")}); err == nil {
		t.Fatal("content accepted as result digest")
	}
}

func TestIntentCurrencySyntax(t *testing.T) {
	for _, tc := range []struct {
		currency string
		valid    bool
	}{{"ABC", true}, {"", false}, {"AB", false}, {"ABCD", false}, {"abc", false}, {"AB1", false}} {
		i := intent(KindTool)
		i.Currency = tc.currency
		if err := i.validate(); (err == nil) != tc.valid {
			t.Errorf("currency %q, valid %t, error %v", tc.currency, tc.valid, err)
		}
	}
}

func TestIntentAcceptsPublishedToolAliases(t *testing.T) {
	alias := agent.ToolAlias(testID, "lookup")
	for _, tc := range []struct {
		alias string
		valid bool
	}{{alias, true}, {"", true}, {strings.ToUpper(alias), false}, {alias[:len(alias)-1], false}, {"invalid_" + alias, false}} {
		i := intent(KindTool)
		i.Affinity.ToolAlias = tc.alias
		if err := i.validate(); (err == nil) != tc.valid {
			t.Errorf("alias %q, valid %t, error %v", tc.alias, tc.valid, err)
		}
	}
}

func TestIntentKindsAndProjectScope(t *testing.T) {
	global := intent(KindAPI)
	global.ProjectID = ""
	if err := global.validate(); err != nil {
		t.Fatalf("global API namespace refused: %v", err)
	}
	global.Kind = KindTool
	if global.validate() == nil {
		t.Fatal("projectless tool accepted")
	}
	unknown := intent(Kind("batch"))
	if unknown.validate() == nil {
		t.Fatal("unknown debit kind accepted")
	}
}

func TestIntentIdentityAndOwners(t *testing.T) {
	i := intent(KindAPI)
	i.CostBound, i.ChargeBound = "0.125", "0.25"
	if err := i.validate(); err != nil {
		t.Fatal(err)
	}
	owners, err := normalizedOwners([]limits.Owner{{ID: testID, Kind: limits.OwnerKey}})
	if err != nil || len(owners) != 2 || owners[0].Basis != limits.BasisCharge || owners[1].Basis != limits.BasisCost {
		t.Fatalf("both accounting bases must survive policy changes: %+v %v", owners, err)
	}
	digest := func(i Intent) [32]byte {
		sum, err := intentDigest(i, owners)
		if err != nil {
			t.Fatal(err)
		}
		return sum
	}
	original := digest(i)
	i.ClaimID = otherID
	if digest(i) != original {
		t.Fatal("private fence changed logical identity")
	}
	i.CostBound = "0.126"
	if digest(i) == original {
		t.Fatal("bound change reused logical identity")
	}
	for _, bad := range []string{"-1", "1e3", "1.0000000000001", strings.Repeat("9", 17)} {
		i.CostBound = bad
		if i.validate() == nil {
			t.Fatalf("accepted invalid finite amount %s", bad)
		}
	}
	i.CostBound = "1"
	i.Affinity.InputDigest = "raw arguments"
	if i.validate() == nil {
		t.Fatal("accepted runtime body in digest metadata")
	}
	for name, refused := range map[string][]limits.Owner{
		"duplicate budget boundary": {{ID: testID, Kind: limits.OwnerKey}, {ID: testID, Kind: limits.OwnerKey}},
		"conflicting account kind":  {{ID: testID, Kind: limits.OwnerKey}, {ID: testID, Kind: limits.OwnerSupply, Basis: limits.BasisCharge}},
		"unknown account kind":      {{ID: testID, Kind: limits.OwnerKind("tenant")}},
	} {
		if _, err := normalizedOwners(refused); err == nil {
			t.Fatalf("accepted %s", name)
		}
	}
}

func TestVersionCacheEvictsOneOwnerWhenFull(t *testing.T) {
	cache := versionCache{seen: map[string]int64{}}
	owner := func(i int) string { return fmt.Sprintf("owner-%d", i) }
	for i := range versionCacheSize {
		cache.record(owner(i), 1)
	}
	cache.record("owner-new", 1)
	current := 0
	for i := range versionCacheSize {
		if cache.current(owner(i), 1) {
			current++
		}
	}
	if current != versionCacheSize-1 || !cache.current("owner-new", 1) {
		t.Fatalf("got %d of the original owners current after recording a new owner at capacity, want %d and the new owner", current, versionCacheSize-1)
	}
	existing := ""
	for i := range versionCacheSize {
		if cache.current(owner(i), 1) {
			existing = owner(i)
			break
		}
	}
	if existing == "" {
		t.Fatal("no original owner stayed current at capacity")
	}
	cache.record(existing, 2)
	current = 0
	for i := range versionCacheSize {
		if cache.current(owner(i), 1) || cache.current(owner(i), 2) {
			current++
		}
	}
	if current != versionCacheSize-1 || !cache.current(existing, 2) || !cache.current("owner-new", 1) {
		t.Fatalf("got %d original owners current after re-recording %s at capacity, want %d with its new version", current, existing, versionCacheSize-1)
	}
}

func TestSettlementRequiresEveryOwnerBasis(t *testing.T) {
	owners := []limits.Owner{
		{ID: testID, Kind: limits.OwnerKey, Basis: limits.BasisCost}, {ID: testID, Kind: limits.OwnerKey, Basis: limits.BasisCharge},
		{ID: otherID, Kind: limits.OwnerSupply, Basis: limits.BasisCost}, {ID: otherID, Kind: limits.OwnerSupply, Basis: limits.BasisCharge},
	}
	accounting := []limits.Snapshot{{OwnerID: testID, Basis: limits.BasisCost}, {OwnerID: testID, Basis: limits.BasisCharge}, {OwnerID: otherID}}
	if !ownersAccounted(owners, accounting) {
		t.Fatal("complete accounting refused")
	}
	if ownersAccounted(owners, accounting[:2]) {
		t.Fatal("unaccounted supply exposure released")
	}
	accounting[1].Basis = limits.BasisCost
	if ownersAccounted(owners, accounting) {
		t.Fatal("consumer charge exposure released with cost-only accounting")
	}
}

func TestUnreadableLedgerNeverClearsExposure(t *testing.T) {
	store := NewStore(unreachablePool(t))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if held, err := store.HasUnknownDebit(ctx, testID, time.Hour); held || err == nil {
		t.Fatalf("an unreadable ledger cleared the key's exposure: %v %v", held, err)
	}
	if err := store.MarkNotSent(ctx, testID, testID); err == nil {
		t.Fatal("an unreadable ledger accepted a not-sent debit")
	}
	runner, err := scripts.NewRunner(refusing{}, "limits")
	if err != nil {
		t.Fatal(err)
	}
	syncer := NewSyncer(store, runner)
	if err := syncer.SyncOwner(ctx, testID); !errors.Is(err, context.Canceled) {
		t.Fatalf("an unreadable ledger rebuilt a projection: %v", err)
	}
	if err := syncer.CheckOwnerAccounting(ctx, testID); !errors.Is(err, context.Canceled) {
		t.Fatalf("unreadable accounting was considered current: %v", err)
	}
	if err := syncer.ReconcileDebits(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("reconciliation silently accepted an unreadable ledger: %v", err)
	}
}

type refusing struct{}

func (refusing) Do(context.Context, ...string) (any, error) {
	return nil, errors.New("connection refused")
}

func (refusing) Pipeline(context.Context, ...[]string) ([]any, error) {
	return nil, errors.New("connection refused")
}
