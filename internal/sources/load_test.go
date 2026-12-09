package sources

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type item struct {
	Name string `json:"name"`
}

func TestLoadJSONFilesSkipsBroken(t *testing.T) {
	reportedReset()
	dir := t.TempDir()
	for _, n := range []string{"a", "dc1/b", "c"} {
		if err := SaveJSON(dir, "x-"+n+".json", item{Name: n}); err != nil {
			t.Fatalf("save %q: %v", n, err)
		}
	}
	for name, body := range map[string]string{"x-empty.json": "", "x-cut.json": `{"name":"cu`, "x-noname.json": `{}`} {
		os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644)
	}
	check := func(i *item) error {
		if i.Name == "" {
			return errors.New("no name")
		}
		return nil
	}
	got, err := LoadJSONFiles[item](dir, "x-", "test", check)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, g := range got {
		names = append(names, g.Name)
	}
	if len(names) != 3 || names[0] != "a" || names[1] != "c" || names[2] != "dc1/b" {
		t.Fatalf("loaded %v, want a, c, dc1/b", names)
	}
	// Reported once per version of a broken file.
	p := filepath.Join(dir, "x-cut.json")
	if reportOnce(p) {
		t.Error("a broken file was reported again without a change")
	}
	os.WriteFile(p, []byte(`{"name":"cut again`), 0o644)
	if !reportOnce(p) {
		t.Error("a changed broken file was not reported")
	}
	if got, err := LoadJSONFiles[item](filepath.Join(dir, "missing"), "x-", "test", nil); err != nil || len(got) != 0 {
		t.Errorf("missing dir: %v, %v", got, err)
	}
}

func TestSafeName(t *testing.T) {
	for in, want := range map[string]string{"mds-a01.json": "mds-a01.json", "powermax-dc1/u1.json": "powermax-dc1_u1.json", `ocp-a\b.json`: "ocp-a_b.json", "pmax 01.json": "pmax 01.json"} {
		if got := SafeName(in); got != want {
			t.Errorf("SafeName(%q) = %q, want %q", in, got, want)
		}
	}
}
