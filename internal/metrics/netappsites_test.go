package metrics

import "testing"

// Sites configured but the datacenter labels not read yet (a pod just
// started): keys are still plain, and state kept by them must wait.
func TestNetAppSitesPending(t *testing.T) {
	defer naSites.Store(naSites.Load())
	naSites.Store(nil)
	if NetAppSitesPending() {
		t.Error("no sites configured: nothing to wait for")
	}
	SetNetAppSites([]string{"A", "B"})
	if !NetAppSitesPending() {
		t.Error("two sites, labels not read: pending")
	}
	SetNetAppDatacenters(map[string][]string{})
	if NetAppSitesPending() {
		t.Error("labels read: not pending")
	}
	SetNetAppSites([]string{"A", "B"}) // a config reload keeps what was read
	if NetAppSitesPending() {
		t.Error("config reload made it pending again")
	}
	naSites.Store(nil)
	SetNetAppSites([]string{"A"})
	if NetAppSitesPending() {
		t.Error("one site: no shared names possible")
	}
}
