package sim

import (
	"fmt"
	"net/http"
	"strconv"
	"sync"
)

// Aria answers the site gives and the tidy fake did not (docs/simulation.md).
const (
	// FaultAriaOddValues: stats values as strings ("1.25"), null, "NaN",
	// "Infinity" and "N/A", some timestamps as strings or in seconds.
	FaultAriaOddValues = "aria-odd-values"
	// FaultAriaVanished: each Aria lists one VM that was deleted since: a
	// stats query naming it is refused whole (404).
	FaultAriaVanished = "aria-vanished"
	// FaultAriaTokenExpiry: a token is refused (401) after 2 stats queries,
	// as if it expired mid-cycle, until the next login. The token that
	// login gives lasts (a real one lasts hours), so a cycle meets the
	// expiry once; each login gives a new token string, so batches that met
	// the same 401 can tell another batch already logged in again.
	FaultAriaTokenExpiry = "aria-token-expiry"
	// FaultAriaPaging: the resource list has no pageInfo.totalCount and
	// pages by at most 100, whatever pageSize was asked.
	FaultAriaPaging = "aria-paging"
)

func init() {
	FaultModes = append(FaultModes, FaultAriaOddValues, FaultAriaVanished, FaultAriaTokenExpiry, FaultAriaPaging)
}

// ariaGhostName is the deleted VM aria-vanished lists.
const ariaGhostName = "deleted-since-list"

// ariaState is per fake Aria: queries since the last login.
var ariaState sync.Map // "%p/idx" -> *ariaCounter

type ariaCounter struct {
	mu      sync.Mutex
	queries int
	logins  int
	// expired: a query was refused since the last login; lasting: the
	// current token was given after one, and does not expire.
	expired, lasting bool
}

func (e *Estate) ariaCounter(idx int) *ariaCounter {
	v, _ := ariaState.LoadOrStore(fmt.Sprintf("%p/%d", e, idx), &ariaCounter{})
	return v.(*ariaCounter)
}

// ariaGhost adds the deleted VM to the list aria-vanished serves.
func (e *Estate) ariaGhost(vms []*VM, morefs []int) ([]*VM, []int) {
	if !e.Fault(FaultAriaVanished) || len(vms) == 0 {
		return vms, morefs
	}
	g := &VM{VC: vms[0].VC, Name: ariaGhostName}
	return append(vms, g), append(morefs, 999999)
}

// ariaLogin starts a new token and returns it (aria-token-expiry).
func (e *Estate) ariaLogin(idx int) string {
	c := e.ariaCounter(idx)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.queries = 0
	c.logins++
	c.lasting, c.expired = c.expired, false
	return "sim-token-" + strconv.Itoa(c.logins)
}

// ariaRefuse answers a stats query that the faults refuse: 401 once the
// token has served 2 queries (not the one given after an expiry), 404 for
// a batch naming the deleted VM.
func (e *Estate) ariaRefuse(w http.ResponseWriter, idx int, ids []string) bool {
	if e.Fault(FaultAriaTokenExpiry) {
		c := e.ariaCounter(idx)
		c.mu.Lock()
		c.queries++
		refuse := !c.lasting && c.queries > 2
		if refuse {
			c.expired = true
		}
		c.mu.Unlock()
		if refuse {
			http.Error(w, `{"message":"The provided token for auth scheme \"OpsToken\" is either invalid or has expired."}`, http.StatusUnauthorized)
			return true
		}
	}
	if e.Fault(FaultAriaVanished) {
		ghosts := map[string]bool{}
		for i := range e.Scale.VCenters {
			ghosts[AriaID(&VM{VC: fmt.Sprintf("vc%02d", i+1), Name: ariaGhostName})] = true
		}
		for _, id := range ids {
			if ghosts[id] {
				http.Error(w, `{"message":"No such resource with id `+id+`"}`, http.StatusNotFound)
				return true
			}
		}
	}
	return false
}

// ariaPageSize caps the page size (aria-paging).
func (e *Estate) ariaPageSize(size int) int {
	if e.Fault(FaultAriaPaging) && size > 100 {
		return 100
	}
	return size
}

// ariaListNoTotal writes the list page without totalCount (aria-paging),
// echoing the page size that was asked, not the one served.
func (e *Estate) ariaListNoTotal(w http.ResponseWriter, r *http.Request, list []any) bool {
	if !e.Fault(FaultAriaPaging) {
		return false
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	asked, _ := strconv.Atoi(r.URL.Query().Get("pageSize"))
	writeJSON(w, map[string]any{"pageInfo": map[string]any{"page": page, "pageSize": asked}, "resourceList": list})
	return true
}

// ariaOddValues rewrites some values and timestamps the way the site may
// send them (aria-odd-values): per resource in turn, values as strings,
// a null and "NaN", "Infinity" and "N/A", timestamps as strings, in seconds.
func (e *Estate) ariaOddValues(values []any) []any {
	if !e.Fault(FaultAriaOddValues) {
		return values
	}
	for i, v := range values {
		sl, _ := v.(map[string]any)["stat-list"].(map[string]any)
		stats, _ := sl["stat"].([]any)
		for _, st := range stats {
			m := st.(map[string]any)
			data, _ := m["data"].([]float64)
			ts, _ := m["timestamps"].([]int64)
			if len(data) == 0 {
				continue
			}
			odd := make([]any, len(data))
			for j, d := range data {
				odd[j] = d
			}
			oddTS := make([]any, len(ts))
			for j, t := range ts {
				oddTS[j] = t
			}
			switch i % 6 {
			case 0:
				for j, d := range data {
					odd[j] = strconv.FormatFloat(d, 'f', -1, 64)
				}
			case 1:
				odd[0] = nil
				odd[len(odd)-1] = "NaN"
			case 2:
				odd[0] = "Infinity"
				odd[len(odd)-1] = "N/A"
			case 3:
				for j, t := range ts {
					oddTS[j] = strconv.FormatInt(t, 10)
				}
			case 4:
				for j, t := range ts {
					oddTS[j] = t / 1000
				}
			}
			m["data"], m["timestamps"] = odd, oddTS
		}
	}
	return values
}
