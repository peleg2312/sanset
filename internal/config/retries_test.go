package config

import (
	"encoding/json"
	"strings"
	"testing"
)

// retries: unset is the default (3), an explicit 0 is no retries.
func TestBudgetRetries(t *testing.T) {
	tests := []struct {
		name    string
		budget  string // YAML budget line; empty = no budget key
		want    int
		wantErr string
	}{
		{name: "unset", want: DefaultRetries},
		{name: "budget without retries", budget: "budget: {max_sessions: 1}", want: DefaultRetries},
		{name: "zero", budget: "budget: {retries: 0}", want: 0},
		{name: "five", budget: "budget: {retries: 5}", want: 5},
		{name: "negative", budget: "budget: {retries: -1}", wantErr: "retries below 0"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			y := "sources:\n  - name: x\n    type: aria\n    url: https://x\n    username: u\n    password_env: P\n"
			if tc.budget != "" {
				y += "    " + tc.budget + "\n"
			}
			c, err := Parse([]byte(y))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			b := c.Sources[0].Budget
			if b.Retries == nil || *b.Retries != tc.want || b.RetryCount() != tc.want {
				t.Fatalf("retries %v / %d, want %d", b.Retries, b.RetryCount(), tc.want)
			}

			// JSON round trip (Settings history and API) keeps the value, 0 included.
			j, err := json.Marshal(c.Sources[0])
			if err != nil {
				t.Fatal(err)
			}
			var back Source
			if err := json.Unmarshal(j, &back); err != nil {
				t.Fatal(err)
			}
			if back.Budget.RetryCount() != tc.want {
				t.Errorf("json round trip: %d, want %d (%s)", back.Budget.RetryCount(), tc.want, j)
			}

			// Settings overlay round trip (YAML) keeps an explicit 0.
			srcs := []Source{c.Sources[0]}
			ob, err := MarshalOverlay(&Overlay{Sources: &srcs})
			if err != nil {
				t.Fatal(err)
			}
			o, err := ParseOverlay(ob)
			if err != nil {
				t.Fatal(err)
			}
			got := o.Apply(c).Sources[0].Budget
			if got.RetryCount() != tc.want {
				t.Errorf("overlay round trip: %d, want %d\n%s", got.RetryCount(), tc.want, ob)
			}
		})
	}
	if (Budget{}).RetryCount() != DefaultRetries {
		t.Error("zero Budget (built in code) must use the default")
	}
}
