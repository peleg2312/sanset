package config

import (
	"fmt"
	"strings"
)

// NetAppExclude is one NetApp cluster, or one SVM of a cluster, that SANset
// leaves out: no topology, no metric reads, no diagnosis, no capacity.
// Names repeat across sites, so an SVM is always keyed with its cluster.
type NetAppExclude struct {
	Cluster string `yaml:"cluster" json:"cluster"`
	SVM     string `yaml:"svm,omitempty" json:"svm,omitempty"` // empty: the whole cluster
}

// CheckNetAppExclude says what is wrong with an exclude list, or nil.
func CheckNetAppExclude(l []NetAppExclude) error {
	seen := map[NetAppExclude]bool{}
	for i, e := range l {
		if strings.TrimSpace(e.Cluster) == "" {
			return fmt.Errorf("netapp_exclude[%d]: cluster is required", i)
		}
		if e.Cluster != strings.TrimSpace(e.Cluster) || e.SVM != strings.TrimSpace(e.SVM) {
			return fmt.Errorf("netapp_exclude[%d]: no spaces around names", i)
		}
		if seen[e] {
			return fmt.Errorf("netapp_exclude[%d]: %s listed twice", i, e.Cluster+"/"+e.SVM)
		}
		seen[e] = true
	}
	return nil
}
