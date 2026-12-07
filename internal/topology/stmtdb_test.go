package topology

import (
	"context"
	"strings"
	"testing"
)

func TestStmtDBCachesStaticQueries(t *testing.T) {
	s, _ := buildFixture(t)
	defer s.Close()
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		var n int
		if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM vms").Scan(&n); err != nil {
			t.Fatal(err)
		}
	}
	long := "SELECT count(*) FROM vms WHERE id IN (" + strings.TrimSuffix(strings.Repeat("?,", 20), ",") + ")"
	args := make([]any, 20)
	for i := range args {
		args[i] = i
	}
	var n int
	if err := s.db.QueryRowContext(ctx, long, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	s.db.mu.Lock()
	_, static := s.db.stmts["SELECT count(*) FROM vms"]
	_, inList := s.db.stmts[long]
	s.db.mu.Unlock()
	if !static || inList {
		t.Fatalf("cached static=%v inList=%v, want true false", static, inList)
	}
	if err := s.db.QueryRowContext(ctx, "SELECT nope FROM nowhere").Scan(&n); err == nil {
		t.Fatal("a bad query must still report its error")
	}
}
