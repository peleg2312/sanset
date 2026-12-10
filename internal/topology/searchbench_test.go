package topology

import (
	"context"
	"os"
	"testing"
)

// SEARCH_DB=/path/topology.db go test -run xxx -bench SearchAnywhere ./internal/topology
// (a copy of the full-scale snapshot; read-only).
func BenchmarkSearchAnywhere(b *testing.B) {
	path := os.Getenv("SEARCH_DB")
	if path == "" {
		b.Skip("SEARCH_DB not set")
	}
	s, err := Open(path)
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	for _, q := range []string{"0001", "5330303031", "PowerMax 000120000001", "000120000001", "b0000", "0", "zzzzqq", "naa.6000", "vm"} {
		b.Run(q, func(b *testing.B) {
			s.Search(ctx, q, 20) // warm the index
			for i := 0; i < b.N; i++ {
				if _, err := s.Search(ctx, q, 20); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
	for _, q := range []string{"b0000", "db0000"} {
		b.Run("vmlist/"+q, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				if _, _, err := s.ListVMs(ctx, VMFilter{Q: q}, Page{Limit: 50}); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run("hostlist/"+q, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				if _, _, err := s.ListHostsFilter(ctx, HostFilter{Q: q}, Page{Limit: 50}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
	b.Run("firstbuild", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			s.searchMu.Lock()
			s.searchIdx = nil
			s.searchMu.Unlock()
			if _, err := s.searchIndex(ctx); err != nil {
				b.Fatal(err)
			}
		}
	})
}
