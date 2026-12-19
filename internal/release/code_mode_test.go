package release

import (
	"github.com/tyk-swe/olp/internal/connectors/config"

	"fmt"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/auth/codex"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/routing"
)

func BenchmarkCodeProviders(b *testing.B) {
	for _, count := range []int{1, 10000, 100000} {
		b.Run(fmt.Sprintf("connections=%d", count), func(b *testing.B) {
			s := &routing.Snapshot{Generation: routing.Generation{ID: uuid.NewString()}, CodeConnections: make(map[string]routing.Configuration, count)}
			for i := range count {
				s.CodeConnections[fmt.Sprintf("revision-%d:provider", i)] = routing.Configuration{Identity: config.Identity[string]{Kind: connectors.KindPlugin, AuthMode: connectors.AuthGrant, ProfileID: codex.ProfileID}}
			}
			if err := s.Compile(); err != nil {
				b.Fatal(err)
			}
			route := code.Route{RevisionID: "revision-0"}
			if got := s.CodeProviders(route, "responses", adapter.HTTP); !slices.Equal(got, []string{"provider"}) {
				b.Fatalf("providers %q", got)
			}
			b.ReportAllocs()
			for b.Loop() {
				s.CodeProviders(route, "responses", adapter.HTTP)
			}
		})
	}
}
