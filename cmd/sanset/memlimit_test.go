package main

import "testing"

func TestGoMemLimit(t *testing.T) {
	for _, tc := range []struct {
		env  map[string]string
		want int64
	}{
		{map[string]string{"SANSET_MEMORY_LIMIT": "4294967296"}, 4294967296 / 100 * 85},
		{map[string]string{"SANSET_MEMORY_LIMIT": "4294967296", "GOMEMLIMIT": "1GiB"}, 0},
		{map[string]string{}, 0},
		{map[string]string{"SANSET_MEMORY_LIMIT": "4Gi"}, 0},
	} {
		if got := goMemLimit(func(k string) string { return tc.env[k] }); got != tc.want {
			t.Errorf("%v: got %d, want %d", tc.env, got, tc.want)
		}
	}
}
