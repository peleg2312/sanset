package sim

import (
	"bytes"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
)

// UCS Central site faults (docs/ucs.md, docs/simulation.md).
const (
	// FaultUCSSessionExpiry: the first cookie of every login pair stops
	// working after 2 reads (552 "Authorization required"), as when the
	// session refresh period passes or Central fails over mid-read.
	FaultUCSSessionExpiry = "ucs-session-expiry"
	// FaultUCSOddWWPNs: adaptorHostFcIf WWPNs without colons, with 0x,
	// upper case, every 7th one "N/A", every 11th unassigned (zeros), and
	// switchId in lower case.
	FaultUCSOddWWPNs = "ucs-odd-wwpns"
	// FaultUCSClassError: every second hourly read (counted by computeSystem
	// reads) answers fcPIo, fabricFcSanPc and fabricFcSanPcEp with an
	// errorCode in a 200.
	FaultUCSClassError = "ucs-class-error"
	// FaultUCSNoAdaptors: adaptorHostFcIf answers no objects (a Central
	// that keeps none); lsServer and vnicFc carry the vHBAs, plus one
	// unassociated profile. Off while ucs-empty is on.
	FaultUCSNoAdaptors = "ucs-no-adaptors"
	// FaultUCSZonedTimes: timeCollected and fault created times carry a zone
	// ("...Z"), and faultInst has one more open fault.
	FaultUCSZonedTimes = "ucs-zoned-times"
)

func init() {
	FaultModes = append(FaultModes, FaultUCSSessionExpiry, FaultUCSOddWWPNs, FaultUCSClassError, FaultUCSNoAdaptors, FaultUCSZonedTimes)
}

// ucsSim is per-estate state of the UCS Central faults.
type ucsSim struct {
	logins  int
	reads   map[string]int // cookie -> reads
	systems int            // computeSystem reads
}

var ucsSims = struct {
	sync.Mutex
	m map[*Estate]*ucsSim
}{m: map[*Estate]*ucsSim{}}

func (e *Estate) ucsState() *ucsSim {
	st := ucsSims.m[e]
	if st == nil {
		st = &ucsSim{reads: map[string]int{}}
		ucsSims.m[e] = st
	}
	return st
}

// ucsCentralFault answers a UCS Central request itself when a fault mode
// says so (true: answered).
func (e *Estate) ucsCentralFault(w http.ResponseWriter, method, class, cookie string) bool {
	ucsSims.Lock()
	defer ucsSims.Unlock()
	st := e.ucsState()
	if e.Fault(FaultUCSSessionExpiry) {
		switch method {
		case "aaaLogin":
			st.logins++
			fmt.Fprintf(w, `<aaaLogin response="yes" outCookie="sim-cookie-%d" outVersion="2.0(1q)"/>`, st.logins)
			return true
		case "configResolveClass":
			var n int
			if _, err := fmt.Sscanf(cookie, "sim-cookie-%d", &n); err == nil && n%2 == 1 {
				st.reads[cookie]++
				if st.reads[cookie] > 2 {
					fmt.Fprint(w, `<configResolveClass response="yes" errorCode="552" errorDescr="Authorization required"/>`)
					return true
				}
			}
		}
	}
	if method != "configResolveClass" {
		return false
	}
	if class == "computeSystem" {
		st.systems++
	}
	switch {
	case e.Fault(FaultUCSClassError) && st.systems%2 == 0 && (class == "fcPIo" || class == "fabricFcSanPc" || class == "fabricFcSanPcEp"):
		fmt.Fprint(w, `<configResolveClass response="yes" errorCode="1" errorDescr="query result exceeds the allowed limit (sansim)"/>`)
		return true
	case e.Fault(FaultUCSOddWWPNs) && !e.Fault(FaultUCSNoAdaptors) && (class == "vnicFc" || class == "vnicFcIf"):
		ucsOddProfiles(e, class, w)
		return true
	case e.Fault(FaultUCSNoAdaptors) && !e.Fault(FaultUCSEmpty) && (class == "adaptorHostFcIf" || class == "lsServer" || class == "vnicFc"):
		var b bytes.Buffer
		b.WriteString(`<configResolveClass response="yes" classId="` + class + `"><outConfigs>`)
		for _, h := range e.Hosts {
			short := strings.SplitN(h.Name, ".", 2)[0]
			switch class {
			case "lsServer":
				fmt.Fprintf(&b, `<lsServer dn="org-root/org-ESX/ls-%s" name="%s" pnDn="compute/sys-%d/%s" assocState="associated"/>`, short, short, 1001+h.UCSDomain, h.Blade)
			case "vnicFc":
				for f, side := range []string{"A", "B"} {
					fmt.Fprintf(&b, `<vnicFc dn="org-root/org-ESX/ls-%s/fc-fc%d" name="fc%d" addr="%s" switchId="%s"/>`, short, f, f, strings.ToUpper(h.HBA[f]), side)
				}
			}
		}
		switch class {
		case "lsServer":
			b.WriteString(`<lsServer dn="org-root/org-ESX/ls-spare" name="spare" pnDn="" assocState="unassociated"/>`)
		case "vnicFc":
			b.WriteString(`<vnicFc dn="org-root/org-ESX/ls-spare/fc-fc0" name="fc0" addr="20:00:00:25:B5:EE:00:01" switchId="A"/>`)
		}
		b.WriteString(`</outConfigs></configResolveClass>`)
		w.Write(b.Bytes())
		return true
	}
	return false
}

// ucsOddProfiles answers vnicFc / vnicFcIf for ucs-odd-wwpns, in step with
// the adaptorHostFcIf rewrite (its i-th vHBA): where the adaptor says "N/A"
// (every 7th) the vnicFc addr has the WWPN (even i) or the vnicFcIf initiator
// does (odd i), and every 21st has it nowhere ("derived", no initiator); where
// the adaptor says zeros (every 11th) vnicFc says "derived" and vnicFcIf has
// it. Every other vHBA: vnicFc addr as written.
func ucsOddProfiles(e *Estate, class string, w http.ResponseWriter) {
	var b bytes.Buffer
	b.WriteString(`<configResolveClass response="yes" classId="` + class + `"><outConfigs>`)
	i := 0
	for _, h := range e.Hosts {
		if h.UCSDomain == 0 && e.Fault(FaultUCSEmpty) {
			continue
		}
		short := strings.SplitN(h.Name, ".", 2)[0]
		for f, side := range []string{"A", "B"} {
			i++
			dn := fmt.Sprintf("org-root/org-ESX/ls-%s/fc-fc%d", short, f)
			addr, init := strings.ToUpper(h.HBA[f]), ""
			switch {
			case i%7 == 0 && i%21 == 0:
				addr = "derived"
			case i%7 == 0 && i%2 == 0:
			case i%7 == 0:
				addr, init = "derived", strings.ToUpper(h.HBA[f])
			case i%11 == 0:
				addr, init = "derived", strings.ToUpper(h.HBA[f])
			}
			switch class {
			case "vnicFc":
				fmt.Fprintf(&b, `<vnicFc dn="%s" name="fc%d" addr="%s" switchId="%s"/>`, dn, f, addr, side)
			case "vnicFcIf":
				if init == "" {
					init = "0"
				}
				fmt.Fprintf(&b, `<vnicFcIf dn="%s/if-default" name="default" initiator="%s" switchId="%s"/>`, dn, init, side)
			}
		}
	}
	b.WriteString(`</outConfigs></configResolveClass>`)
	w.Write(b.Bytes())
}

var (
	ucsWWNAttr      = regexp.MustCompile(`wwn="([0-9A-Fa-f:]{23})" switchId="([AB])"`)
	ucsTimeAttr     = regexp.MustCompile(`(timeCollected|created)="([0-9T:.-]+)"`)
	ucsFaultsClosed = []byte(`</outConfigs>`)
)

// ucsCentralRewrite changes a finished class answer for the value faults.
func (e *Estate) ucsCentralRewrite(b *bytes.Buffer, class string) {
	out := b.Bytes()
	if e.Fault(FaultUCSOddWWPNs) && class == "adaptorHostFcIf" {
		i := 0
		out = ucsWWNAttr.ReplaceAllFunc(out, func(m []byte) []byte {
			i++
			sm := ucsWWNAttr.FindSubmatch(m)
			hex := strings.ReplaceAll(string(sm[1]), ":", "")
			w := strings.ToUpper(hex)
			switch {
			case i%7 == 0:
				w = "N/A"
			case i%11 == 0:
				w = "00:00:00:00:00:00:00:00"
			case i%2 == 0:
				w = "0x" + strings.ToLower(hex)
			}
			return []byte(fmt.Sprintf(`wwn="%s" switchId="%s"`, w, strings.ToLower(string(sm[2]))))
		})
	}
	if e.Fault(FaultUCSZonedTimes) && (class == "fcStats" || class == "fcErrStats" || class == "faultInst") {
		out = ucsTimeAttr.ReplaceAll(out, []byte(`$1="${2}Z"`))
		if class == "faultInst" {
			extra := fmt.Sprintf(`<faultInst dn="compute/sys-1001/switch-A/slot-1/switch-fc/port-1/fault-F9002" code="F9002" severity="minor" descr="FC uplink 1/1 on fabric interconnect A: zoned time (sansim)" created="%sZ"/>`,
				e.started.UTC().Format("2006-01-02T15:04:05.000"))
			out = bytes.Replace(out, ucsFaultsClosed, append([]byte(extra), ucsFaultsClosed...), 1)
		}
	}
	out = e.ucsCentralLost(out, class)
	out = bytes.Clone(out)
	b.Reset()
	b.Write(out)
	e.ucsCentralRewrite2(b, class)
}
