package config

import (
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// configKeys lists every key config.yaml can hold, as dotted paths
// ("api.auth.ldap_urls", "sources[].aria.batch_size"). Maps are leaves.
func configKeys(t reflect.Type, prefix string, out *[]string) {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Map {
		if t.Kind() == reflect.Slice {
			prefix += "[]"
		}
		if t.Kind() == reflect.Map {
			return
		}
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || t == reflect.TypeOf(Duration{}) {
		return
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := f.Tag.Get("yaml")
		if tag == "-" || !f.IsExported() {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		if strings.Contains(opts, "inline") {
			configKeys(f.Type, prefix, out)
			continue
		}
		if name == "" {
			name = strings.ToLower(f.Name)
		}
		p := name
		if prefix != "" {
			p = prefix + "." + name
		}
		*out = append(*out, p)
		configKeys(f.Type, p, out)
	}
}

// TestConfigKeysDocumented: docs/config.md lists every key config.yaml can
// hold, and nothing else. A new field without a line there, or a line left
// behind after a rename, fails here.
func TestConfigKeysDocumented(t *testing.T) {
	b, err := os.ReadFile("../../docs/config.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	var keys []string
	configKeys(reflect.TypeOf(Config{}), "", &keys)
	known := map[string]bool{}
	for _, k := range keys {
		known[k] = true
		if !strings.Contains(k, ".") { // top-level sections are the headings
			continue
		}
		if !strings.Contains(doc, "`"+k+"`") {
			t.Errorf("docs/config.md does not list `%s`", k)
		}
	}
	// Every key in the first column of a table must exist.
	listed := regexp.MustCompile("(?m)^\\| `([a-z_.\\[\\]]+)` \\|")
	n := 0
	for _, m := range listed.FindAllStringSubmatch(doc, -1) {
		n++
		if !known[m[1]] {
			t.Errorf("docs/config.md lists `%s`, which the code does not read", m[1])
		}
	}
	if n < len(keys)/2 {
		t.Fatalf("only %d table rows found in docs/config.md", n)
	}
	if len(keys) < 200 {
		t.Fatalf("walker found only %d keys", len(keys))
	}
}

// The config: sections of the starter Helm values hold only keys config.yaml
// knows (helm itself would pass a typo through to the pods, which then stop).
func TestHelmValuesConfigKeys(t *testing.T) {
	for _, f := range []string{"../../deploy/bundle/site-values.example.yaml", "../../deploy/helm/sanset/values.yaml", "../../deploy/helm/ci/full-values.yaml", "../../deploy/helm/ci/external-values.yaml"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var v struct {
			Config yaml.Node `yaml:"config"`
		}
		if err := yaml.Unmarshal(b, &v); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if v.Config.Kind == 0 {
			continue
		}
		out, err := yaml.Marshal(&v.Config)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := parseRaw(out); err != nil {
			t.Errorf("%s config: %v", f, err)
		}
	}
}
