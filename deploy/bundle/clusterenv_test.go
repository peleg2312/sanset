package bundle

import (
	"os"
	"regexp"
	"testing"
)

// Every setting in cluster.env.example (set or commented out) is one
// cluster.sh reads, so a renamed variable cannot leave the example behind.
func TestClusterEnvExampleKeysAreRead(t *testing.T) {
	ex, err := os.ReadFile("cluster.env.example")
	if err != nil {
		t.Fatal(err)
	}
	sh, err := os.ReadFile("cluster.sh")
	if err != nil {
		t.Fatal(err)
	}
	keys := regexp.MustCompile(`(?m)^#? ?([A-Z][A-Z0-9_]+)=`).FindAllSubmatch(ex, -1)
	if len(keys) < 10 {
		t.Fatalf("only %d keys in cluster.env.example", len(keys))
	}
	for _, k := range keys {
		if !regexp.MustCompile(`\$\{?` + string(k[1]) + `\b`).Match(sh) {
			t.Errorf("cluster.env.example sets %s, which cluster.sh never reads", k[1])
		}
	}
}
