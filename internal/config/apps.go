package config

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// Apps tags VMs, hosts, clusters, datastores, LUNs, storage groups and
// OpenShift clusters with an application and its owner team: ordered rules on
// names, plus explicit tags imported from CSV. An explicit tag beats a rule.
type Apps struct {
	Rules []AppRule `yaml:"rules" json:"rules"`
	// Tags is CSV text, one "name,kind,app,owner" line per object (a header
	// line is allowed). Kept as text: 20,000 tags as YAML maps would not fit
	// the 1 MiB ConfigMap the Settings overlay lives in.
	Tags string `yaml:"tags,omitempty" json:"tags"`
}

// AppRule names the app of every object of one kind whose name matches.
type AppRule struct {
	Kind  string `yaml:"kind" json:"kind"`   // vm | host | cluster | datastore | lun | sg | ocp
	Match string `yaml:"match" json:"match"` // Go regular expression on the name (a LUN's name is its NAA)
	App   string `yaml:"app" json:"app"`     // template with $1, ${name}; default $1, or the whole match without a group
	Owner string `yaml:"owner,omitempty" json:"owner"`
}

// AppTag is one explicit tag (a CSV line).
type AppTag struct {
	Name, Kind, App, Owner string
}

// App kinds. A cluster's app is the default of its VMs and hosts; an
// OpenShift cluster's the default of the storage its volumes use.
var AppKinds = []string{"vm", "host", "cluster", "datastore", "lun", "sg", "ocp"}

// Limits: the overlay is one ConfigMap (1 MiB in all).
const (
	MaxAppRules    = 200
	MaxAppTags     = 20000
	MaxAppTagBytes = 600 << 10
	MaxAppName     = 64 // app and owner names
)

func appKind(k string) bool {
	for _, x := range AppKinds {
		if k == x {
			return true
		}
	}
	return false
}

// AppKindAlias accepts the words people put in a CSV.
func AppKindAlias(k string) string {
	k = strings.ToLower(strings.TrimSpace(k))
	switch k {
	case "storage group", "storagegroup", "storage_group", "group":
		return "sg"
	case "esx", "esxi", "esxi host":
		return "host"
	case "openshift", "ocp cluster":
		return "ocp"
	case "device", "naa", "volume":
		return "lun"
	case "ds":
		return "datastore"
	}
	return k
}

// ParseAppTags reads tag CSV: name,kind,app[,owner]. A first line whose
// second field is "kind" is a header. Blank lines and lines starting with #
// are skipped. Errors name the line.
func ParseAppTags(text string) ([]AppTag, error) {
	if len(text) > MaxAppTagBytes {
		return nil, fmt.Errorf("apps: the tag list is %d KiB; at most %d KiB fit in the settings", len(text)>>10, MaxAppTagBytes>>10)
	}
	r := csv.NewReader(strings.NewReader(text))
	r.FieldsPerRecord = -1
	r.Comment = '#'
	r.TrimLeadingSpace = true
	var out []AppTag
	seen := map[[2]string]int{}
	for n := 0; ; n++ {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		line, _ := r.FieldPos(0)
		if err != nil {
			return nil, fmt.Errorf("apps: tags line %d: %w", line, err)
		}
		if n == 0 && len(rec) > 1 && strings.EqualFold(strings.TrimSpace(rec[1]), "kind") {
			continue
		}
		if len(rec) == 1 && strings.TrimSpace(rec[0]) == "" {
			continue
		}
		if len(rec) < 3 || len(rec) > 4 {
			return nil, fmt.Errorf("apps: tags line %d: want name,kind,app,owner", line)
		}
		t := AppTag{Name: strings.TrimSpace(rec[0]), Kind: AppKindAlias(rec[1]), App: strings.TrimSpace(rec[2])}
		if len(rec) == 4 {
			t.Owner = strings.TrimSpace(rec[3])
		}
		switch {
		case t.Name == "":
			return nil, fmt.Errorf("apps: tags line %d: name is empty", line)
		case !appKind(t.Kind):
			return nil, fmt.Errorf("apps: tags line %d: kind %q: use one of %s", line, rec[1], strings.Join(AppKinds, ", "))
		case t.App == "":
			return nil, fmt.Errorf("apps: tags line %d: app is empty", line)
		case len(t.App) > MaxAppName || len(t.Owner) > MaxAppName:
			return nil, fmt.Errorf("apps: tags line %d: app and owner are at most %d characters", line, MaxAppName)
		}
		k := [2]string{t.Kind, strings.ToLower(t.Name)}
		if i, ok := seen[k]; ok {
			out[i] = t // the last line for an object wins
			continue
		}
		seen[k] = len(out)
		out = append(out, t)
		if len(out) > MaxAppTags {
			return nil, fmt.Errorf("apps: more than %d tags; tag clusters or use rules for the rest", MaxAppTags)
		}
	}
	return out, nil
}

// FormatAppTags writes tags back as CSV with a header, the stored form.
func FormatAppTags(tags []AppTag) string {
	if len(tags) == 0 {
		return ""
	}
	var b strings.Builder
	w := csv.NewWriter(&b)
	w.Write([]string{"name", "kind", "app", "owner"})
	for _, t := range tags {
		w.Write([]string{t.Name, t.Kind, t.App, t.Owner})
	}
	w.Flush()
	return b.String()
}

func (a Apps) validate() []error {
	var errs []error
	if len(a.Rules) > MaxAppRules {
		errs = append(errs, fmt.Errorf("api.apps: at most %d rules", MaxAppRules))
	}
	for i, r := range a.Rules {
		if _, err := regexp.Compile(r.Match); err != nil || r.Match == "" {
			errs = append(errs, fmt.Errorf("api.apps.rules[%d]: match must be a regular expression: %v", i, err))
		}
		if !appKind(r.Kind) {
			errs = append(errs, fmt.Errorf("api.apps.rules[%d]: kind must be one of %s", i, strings.Join(AppKinds, ", ")))
		}
		if len(r.App) > MaxAppName || len(r.Owner) > MaxAppName {
			errs = append(errs, fmt.Errorf("api.apps.rules[%d]: app and owner are at most %d characters", i, MaxAppName))
		}
	}
	if _, err := ParseAppTags(a.Tags); err != nil {
		errs = append(errs, err)
	}
	return errs
}

// ErrOverlayTooBig: the overlay must fit one ConfigMap.
var ErrOverlayTooBig = errors.New("settings would not fit the ConfigMap (1 MiB): use fewer app tags, or rules")

// MaxOverlayBytes leaves room under the 1 MiB ConfigMap limit for metadata.
const MaxOverlayBytes = 900 << 10
