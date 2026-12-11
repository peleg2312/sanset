package gamelab

import (
	"fmt"
	"net/http"
	"regexp"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
)

// callTimeout bounds every single call to a lab system; jobTimeout bounds
// the wait for an asynchronous ONTAP job or a vSphere task.
var (
	callTimeout = 30 * time.Second
	jobTimeout  = 2 * time.Minute
)

// Strict shapes of every param (and of every value a Read returns that an
// undo sends back). Nothing outside them reaches a command line, a URL or a
// request body: the allow-list must not be a command injection path.
var (
	reName     = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)                                    // svm, lif, zone, zoneset, policy, alias
	reLUNPath  = regexp.MustCompile(`^/vol/[A-Za-z0-9_.-]{1,203}(/[A-Za-z0-9_.-]{1,255}){1,2}$`) // /vol/vol/lun or /vol/vol/qtree/lun
	reCount    = regexp.MustCompile(`^[1-9][0-9]{0,8}$`)                                         // iops (> 0)
	reLimit    = regexp.MustCompile(`^(-1|0|[1-9][0-9]{0,9})$`)                                  // vSphere limit, -1 = unlimited
	reUpDown   = regexp.MustCompile(`^(up|down)$`)
	reBool     = regexp.MustCompile(`^(true|false)$`)
	rePort     = regexp.MustCompile(`^(fc[0-9]{1,2}/[0-9]{1,3}|port-channel[0-9]{1,4}|vfc[0-9]{1,4})$`)
	reVSAN     = regexp.MustCompile(`^[0-9]{1,4}$`)
	reSpeed    = regexp.MustCompile(`^(1000|2000|4000|8000|10000|16000|32000|64000|auto)$`)
	reOldSpeed = regexp.MustCompile(`^(1000|2000|4000|8000|10000|16000|32000|64000|auto|auto max [0-9]{4,5})$`)
	reWWN      = `[0-9a-fA-F]{2}(:[0-9a-fA-F]{2}){7}`
	reMember   = regexp.MustCompile(`^member (` +
		`(pwwn|fwwn|nwwn) ` + reWWN +
		`|(fcalias|device-alias) [A-Za-z0-9_.-]{1,64}` +
		`|fcid 0x[0-9a-fA-F]{6}` +
		`|interface fc[0-9]{1,2}/[0-9]{1,3}( swwn ` + reWWN + `)?` +
		`)( (init|target|both))?$`)
	reHost   = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,255}$`)
	reNAA    = regexp.MustCompile(`^(naa|eui|t10|mpx)\.[A-Za-z0-9:._-]{1,128}$`)
	rePSP    = regexp.MustCompile(`^VMW_PSP_(MRU|RR|FIXED)$`)
	reAnyPSP = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`) // a before value may be a vendor plugin's
	reVMName = regexp.MustCompile(`^[A-Za-z0-9 _.()-]{1,80}$`)
	reDisk   = regexp.MustCompile(`^Hard disk [0-9]{1,3}$`)
)

// rule is one param's shape.
type rule struct {
	re   *regexp.Regexp
	what string
}

// paramRules are the shapes per kind and param.
var paramRules = map[string]map[string]rule{
	"ontap-lun-qos":   {"svm": {reName, "an SVM name"}, "path": {reLUNPath, "a LUN path /vol/<volume>/<lun>"}, "iops": {reCount, "a positive number of IOPS"}, "policy": {reName, "a policy name of letters, digits, _ . -"}},
	"ontap-lif-admin": {"svm": {reName, "an SVM name"}, "lif": {reName, "a LIF name"}, "state": {reUpDown, "up or down"}},
	"mds-port-speed":  {"port": {rePort, "an interface such as fc1/28 or port-channel10"}, "speed": {reSpeed, "a speed in Mb/s (1000-64000) or auto"}},
	"mds-port-shut":   {"port": {rePort, "an interface such as fc1/28 or port-channel10"}},
	"mds-zone-member": {"zone": {reName, "a zone name"}, "vsan": {reVSAN, "a VSAN number"}, "member": {reMember, `a member line such as "member pwwn 20:00:00:25:b5:aa:00:01" or "member fcalias esx01_hba0"`}, "zoneset": {reName, "a zoneset name"}},
	"vc-lun-psp":      {"host": {reHost, "an ESXi host name"}, "naa": {reNAA, "a device canonical name such as naa.600..."}, "policy": {rePSP, "VMW_PSP_MRU, VMW_PSP_RR or VMW_PSP_FIXED"}},
	"vc-disk-iops":    {"vm": {reVMName, "a VM name"}, "disk": {reDisk, `a disk label such as "Hard disk 2"`}, "iops": {reLimit, "an IOPS limit (-1 = unlimited)"}},
	"vc-cpu-limit":    {"vm": {reVMName, "a VM name"}, "mhz": {reLimit, "a CPU limit in MHz (-1 = unlimited)"}},
}

// validate is Check plus the strict shape of every param, and that a is
// meant for sys (when it names a system).
func validate(a Action, sys System) error {
	if err := Check(a, sys.Type); err != nil {
		return err
	}
	if a.System != "" && a.System != sys.Name {
		return fmt.Errorf("gamelab: the action is for %q, this executor is for %q", a.System, sys.Name)
	}
	for p, r := range paramRules[a.Kind] {
		if v := a.Params[p]; v != "" && !r.re.MatchString(v) {
			return fmt.Errorf("gamelab: %s: %s must be %s", a.Kind, p, r.what)
		}
	}
	if a.Kind == "mds-zone-member" {
		if n := atoi(a.Params["vsan"]); n < 1 || n > 4094 {
			return fmt.Errorf("gamelab: mds-zone-member: vsan must be 1-4094")
		}
	}
	return nil
}

// before reads key k of a State and checks its shape: a State may have been
// stored and read back, so it is checked like a param before it is sent.
func before(s State, k string, re *regexp.Regexp) (string, error) {
	v, ok := s[k]
	if !ok {
		return "", fmt.Errorf("gamelab: the state before has no %s (read it first)", k)
	}
	if !re.MatchString(v) {
		return "", fmt.Errorf("gamelab: the state before has an unexpected %s %q", k, v)
	}
	return v, nil
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return -1
		}
		n = n*10 + int(c-'0')
		if n > 1<<30 {
			return -1
		}
	}
	return n
}

// httpClient is a client for a lab system's REST or NX-API: SANset's
// transport (no proxy, the system's CA, server name and lab-only skip,
// dial/handshake/header timeouts) and a whole-call timeout.
func httpClient(sys System) (*http.Client, error) {
	rt, err := httpx.NewTransport(httpx.Options{CAFile: sys.CAFile, TLSServerName: sys.TLSServerName,
		InsecureSkipVerify: sys.Insecure, ResponseHeaderTimeout: callTimeout})
	if err != nil {
		return nil, err
	}
	return &http.Client{Transport: rt, Timeout: callTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, nil
}
