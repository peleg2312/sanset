package httpx

import (
	"errors"
	"testing"
	"time"
)

// budget.retries has no upper bound in the config: a high value must keep
// the backoff within (0, 30 s], not overflow (500ms<<36 is negative and
// rand.Int64N panics on it).
func TestBackoffNeverOverflows(t *testing.T) {
	for _, attempt := range []int{1, 2, 7, 36, 40, 64, 100, 1000} {
		for range 20 {
			d := backoff(attempt, errors.New("x"))
			if d <= 0 || d > 30*time.Second {
				t.Fatalf("attempt %d: backoff %v, want (0, 30s]", attempt, d)
			}
		}
	}
}
