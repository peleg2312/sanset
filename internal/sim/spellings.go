package sim

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// FaultIDSpellings makes every source spell the ids they share the way real
// sources differ, each source its own way (site day 2026-12-10: PowerFlex eui
// ids, FE port names, MDS port names, NetApp without serial). The estate is
// the same; only the spelling moves, so every join and count must match the
// run without it (TestSpellingsSite).
//
// It works at each server's edge: the answer is rewritten on its way out,
// and the ids the client echoes back (a port id in a filter, a device id in
// a request body) are turned back before the simulator looks at them, so
// the simulator itself keeps one canonical spelling. The spellings per
// source are in spellSet; which real tool spells like that is a guess where
// the comment says so.
const FaultIDSpellings = "id-spellings"

func init() { FaultModes = append(FaultModes, FaultIDSpellings) }

// spellRule rewrites one id kind. re matches inside a body (JSON, XML or
// text); fn gets the submatches.
type spellRule struct {
	re *regexp.Regexp
	fn func(m []string) string
}

func (r spellRule) apply(s string) string {
	return r.re.ReplaceAllStringFunc(s, func(x string) string { return r.fn(r.re.FindStringSubmatch(x)) })
}

func rule(expr string, fn func(m []string) string) spellRule {
	return spellRule{regexp.MustCompile(expr), fn}
}

func applyRules(s string, rs []spellRule) string {
	for _, r := range rs {
		s = r.apply(s)
	}
	return s
}

// spellSet is one source's way of writing ids: out for answers, in for the
// ids the client sends back (query string and body).
type spellSet struct {
	out, in []spellRule
	// inQuery: rules only for the query string (a short director "1D" is
	// not safe to turn back inside a body).
	inQuery []spellRule
}

// ---- WWPN, NAA, EUI styles

const canonWWPN = `\b[0-9a-fA-F]{2}(?::[0-9a-fA-F]{2}){7}\b`

// spWWPN writes a canonical (lower case, colons) WWPN in a style.
func spWWPN(style, w string) string {
	bare := strings.ReplaceAll(strings.ToLower(w), ":", "")
	switch style {
	case "UC": // upper case, colons
		return strings.ToUpper(w)
	case "UB": // upper case, no separator
		return strings.ToUpper(bare)
	case "LB":
		return bare
	case "0x": // 0x prefix, lower case
		return "0x" + bare
	case "UD": // upper case, dashes
		return strings.ToUpper(strings.ReplaceAll(w, ":", "-"))
	case "LD":
		return strings.ReplaceAll(strings.ToLower(w), ":", "-")
	}
	return strings.ToLower(w) // "LC"
}

// spNAA writes the 32 hex digits of an NAA type 6 (starts with "6"), or of
// an EUI, in a style. prefix is "naa." or "eui.".
func spNAA(style, prefix, h string) string {
	switch style {
	case "P-U": // upper-case prefix and digits: "NAA.6000..."
		return strings.ToUpper(prefix) + strings.ToUpper(h)
	case "bare": // no prefix, 32 digits
		return h
	case "0x": // 0x and 32 digits: 34 characters
		return "0x" + h
	case "pU": // lower-case prefix, upper-case digits
		return prefix + strings.ToUpper(h)
	}
	return prefix + h
}

func wwpnRule(style string) spellRule {
	return rule(canonWWPN, func(m []string) string { return spWWPN(style, m[0]) })
}
func naaRule(style string) spellRule {
	return rule(`\bnaa\.([0-9a-f]{32})\b`, func(m []string) string { return spNAA(style, "naa.", m[1]) })
}
func euiRule(style string) spellRule {
	return rule(`\beui\.([0-9a-f]{32})\b`, func(m []string) string { return spNAA(style, "eui.", m[1]) })
}

// quotedHexRule writes every quoted lower-case hex string of n digits.
func quotedHexRule(n int, fn func(string) string) spellRule {
	return rule(fmt.Sprintf(`"([0-9a-f]{%d})"`, n), func(m []string) string { return `"` + fn(m[1]) + `"` })
}

// hostRule writes the sim's host names ("esx0001.corp.local").
func hostRule(fn func(short string) string) spellRule {
	return rule(`\b(esx\d+)\.corp\.local\b`, func(m []string) string { return fn(m[1]) })
}

var (
	reFEPortSp  = regexp.MustCompile(`(?i)\b(?:FA-)?(\d+)D:0*(\d+)\b`)
	reFEDirSp   = regexp.MustCompile(`(?i)\bFA-(\d+)D\b`)
	reFEShortSp = regexp.MustCompile(`([(;,])(\d+)D([;),])`)
)

// feBack turns every spelling of an FE port or director in a query back to
// "FA-1D:4" / "FA-1D".
func feBack(s string) string {
	s = reFEPortSp.ReplaceAllStringFunc(s, func(x string) string {
		m := reFEPortSp.FindStringSubmatch(x)
		return "FA-" + m[1] + "D:" + m[2]
	})
	s = reFEDirSp.ReplaceAllStringFunc(s, func(x string) string {
		return "FA-" + reFEDirSp.FindStringSubmatch(x)[1] + "D"
	})
	for i := 0; i < 2; i++ { // overlapping separators: twice
		s = reFEShortSp.ReplaceAllString(s, "${1}FA-${2}D${3}")
	}
	return s
}

// ---- the sets

// spellSetFor is the spelling of one source. src is "kup", "mds", "uni",
// "ucs", "pf", "ocp", "harvest" or "aria"; idx tells instances apart
// (Unisphere server, PowerFlex system, ONTAP cluster, Aria instance).
func spellSetFor(src string, idx int) spellSet {
	var s spellSet
	switch src {
	case "mds":
		// NX-OS prints lower case; this one prints upper case, and
		// zero-pads port numbers ("fc01/01", as some tools show them).
		s.out = []spellRule{wwpnRule("UC"),
			rule(`\bfc(\d+)/(\d+)\b`, func(m []string) string {
				a, _ := strconv.Atoi(m[1])
				b, _ := strconv.Atoi(m[2])
				return fmt.Sprintf("fc%02d/%02d", a, b)
			})}
		s.in = []spellRule{rule(`\bfc0*(\d+)/0*(\d+)\b`, func(m []string) string { return "fc" + m[1] + "/" + m[2] })}
	case "uni":
		// Server 0: upper-case bare WWPNs and NAAs, device ids without
		// leading zeros, FE ports "fa-1d:04". Server 1: 0x WWPNs, "0x"
		// NAAs (34 characters), lower-case device ids, short FE ports
		// "1D:4", the array serial without its leading zeros.
		wstyle, nstyle := "UB", "bare"
		if idx%2 == 1 {
			wstyle, nstyle = "0x", "0x"
		}
		bareNAA := rule(`"((?:effective_)?wwn)":"([0-9a-f]{32})"`, func(m []string) string {
			h := m[2]
			if idx%2 == 0 {
				h = strings.ToUpper(h)
			} else {
				h = "0x" + h
			}
			_ = nstyle
			return `"` + m[1] + `":"` + h + `"`
		})
		s.out = []spellRule{wwpnRule(wstyle), bareNAA,
			quotedHexRule(16, func(h string) string { return spWWPN(wstyle, h) }),
			rule(`"(id|volumeId|volume_id|deviceId)":"([0-9A-Fa-f]{5})"`, func(m []string) string {
				id := m[2]
				if idx%2 == 0 {
					id = strings.ToUpper(strings.TrimLeft(id, "0")) // 00ABC -> ABC
					if id == "" {
						id = "0"
					}
				} else {
					id = strings.ToLower(id) // 00abc
				}
				return `"` + m[1] + `":"` + id + `"`
			}),
			rule(`"(FA-\d+D):(\d+)"`, func(m []string) string {
				if idx%2 == 0 {
					p, _ := strconv.Atoi(m[2])
					return fmt.Sprintf(`"%s:%02d"`, strings.ToLower(m[1]), p)
				}
				return `"` + strings.TrimPrefix(m[1], "FA-") + ":" + m[2] + `"`
			}),
			rule(`"(FA-\d+D)"`, func(m []string) string {
				if idx%2 == 0 {
					return `"` + strings.ToLower(m[1]) + `"`
				}
				return `"` + strings.TrimPrefix(m[1], "FA-") + `"`
			}),
		}
		if idx%2 == 1 {
			// The serial without its leading zeros (what the number form
			// of the list gives); the client pads it to 12 digits again.
			s.out = append(s.out, rule(`"(0001200000\d\d)"`, func(m []string) string { return `"` + strings.TrimLeft(m[1], "0") + `"` }))
		}
		s.in = append(s.in, rule(`"(volumeStartRange|volumeEndRange)":"([0-9A-Fa-f]{1,5})"`, func(m []string) string {
			return `"` + m[1] + `":"` + strings.ToUpper(strings.Repeat("0", 5-len(m[2]))+m[2]) + `"`
		}))
	case "ucs":
		// Lower case WWPNs (UCS prints upper case) and the service profile
		// named as a FQDN in upper case.
		s.out = []spellRule{rule(canonWWPN, func(m []string) string {
			if m[0][len(m[0])-1]%2 == 0 {
				return spWWPN("LC", m[0])
			}
			return spWWPN("UD", m[0])
		}),
			rule(`\bls-(esx\d+)\b`, func(m []string) string { return "ls-" + strings.ToUpper(m[1]) + ".CORP.LOCAL" })}
	case "pf":
		// Ids in upper case; SDC names upper-case short names.
		s.out = []spellRule{quotedHexRule(16, strings.ToUpper), hostRule(func(sh string) string { return strings.ToUpper(sh) }),
			rule(`"([0-9a-f]{16}-[0-9a-f]{16})"`, func(m []string) string { return `"` + strings.ToUpper(m[1]) + `"` })}
		s.in = []spellRule{rule(`\b([0-9A-F]{16})\b`, func(m []string) string { return strings.ToLower(m[1]) })}
	case "ocp":
		// The PowerMax handle's device id as a tool prints it: no leading
		// zeros and lower case; PowerFlex handles in upper case.
		s.out = []spellRule{
			rule(`-(0001200000\d\d)-([0-9A-F]{5})"`, func(m []string) string {
				id := strings.ToLower(strings.TrimLeft(m[2], "0"))
				if id == "" {
					id = "0"
				}
				// The array serial as some tools print it: in full, the last 4
				// digits ("0001"), or without its leading zeros. Each of the
				// estate's arrays ends differently, so each fits one array.
				ser := m[1]
				switch n, _ := strconv.Atoi(m[1][10:]); n % 3 {
				case 1:
					ser = m[1][8:]
				case 2:
					ser = strings.TrimLeft(m[1], "0")
				}
				return "-" + ser + "-" + id + `"`
			}),
			rule(`"([0-9a-f]{16}-[0-9a-f]{16})"`, func(m []string) string { return `"` + strings.ToUpper(m[1]) + `"` }),
		}
	case "harvest":
		// LIF WWPNs: upper-case dashes on cluster 0, lower-case bare on the
		// others. LUN serials: the 12-character text on cluster 0
		// (serial_number), upper-case hex on the others.
		style := "LB"
		if idx%2 == 0 {
			style = "UD"
		}
		s.out = []spellRule{wwpnRule(style),
			rule(`serial_hex="([0-9a-f]{24})"`, func(m []string) string {
				if idx%2 == 1 {
					return `serial_hex="` + strings.ToUpper(m[1]) + `"`
				}
				b, _ := hex.DecodeString(m[1])
				return `serial_number="` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(string(b)) + `"`
			})}
	case "aria":
		// The vCenter adapter's URL: FQDN in upper case with a port on
		// instance 0, the short name on the others.
		s.out = []spellRule{rule(`https://(vc\d+)\.corp\.local/sdk`, func(m []string) string {
			if idx%2 == 0 {
				return "https://" + strings.ToUpper(m[1]) + ".CORP.LOCAL:443/sdk"
			}
			return "https://" + m[1] + "/sdk"
		})}
	}
	return s
}

// kupSpellSet is the spelling of one kuparashit vCenter's files. vc01
// writes upper-case NAAs, bare upper-case WWPNs and EUIs with the prefix in
// upper case; the others bare NAAs and EUIs (32 digits, no prefix), WWPNs
// with dashes, host names in upper case and the vCenter as a FQDN.
func kupSpellSet(vc string) spellSet {
	if vc == "vc01" {
		return spellSet{out: []spellRule{wwpnRule("UB"), naaRule("P-U"), euiRule("P-U")}}
	}
	// The style also depends on the id (a tool that changed its output
	// between runs, or two scripts feeding one file).
	mixed := func(re string, prefix string, a, b string) spellRule {
		return rule(re, func(m []string) string {
			h := m[len(m)-1]
			if h[len(h)-1]%2 == 0 {
				return spNAA(a, prefix, m[1])
			}
			return spNAA(b, prefix, m[1])
		})
	}
	return spellSet{out: []spellRule{
		rule(canonWWPN, func(m []string) string {
			if m[0][len(m[0])-1]%2 == 0 {
				return spWWPN("LD", m[0])
			}
			return spWWPN("0x", m[0])
		}),
		mixed(`\bnaa\.([0-9a-f]{32})\b`, "naa.", "bare", "0x"), mixed(`\beui\.([0-9a-f]{32})\b`, "eui.", "bare", "pU"),
		hostRule(func(sh string) string { return strings.ToUpper(sh) + ".CORP.LOCAL" }),
		rule(`"vc":"(vc\d+)"`, func(m []string) string { return `"vc":"` + strings.ToUpper(m[1]) + `.corp.local"` })}}
}

// spellKup rewrites one vCenter's export (JSON) when id-spellings is on.
func (e *Estate) spellKup(vc string, x *kupExport) *kupExport {
	if !e.Fault(FaultIDSpellings) {
		return x
	}
	b, err := json.Marshal(x)
	if err != nil {
		return x
	}
	b = []byte(applyRules(string(b), kupSpellSet(vc).out))
	out := &kupExport{}
	if err := json.Unmarshal(b, out); err != nil {
		panic("sim id-spellings: " + err.Error())
	}
	return out
}

// ---- the middleware

type spellRecorder struct {
	h    http.Header
	code int
	body bytes.Buffer
}

func (r *spellRecorder) Header() http.Header         { return r.h }
func (r *spellRecorder) WriteHeader(c int)           { r.code = c }
func (r *spellRecorder) Write(b []byte) (int, error) { return r.body.Write(b) }

// spellWrap serves h with the spelling of src when id-spellings is on. The
// fault is read per request (SetFaults may run after the handler is made).
func (e *Estate) spellWrap(src string, idx int, h http.Handler) http.Handler {
	set := spellSetFor(src, idx)
	if len(set.out) == 0 && len(set.in) == 0 {
		return h
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !e.Fault(FaultIDSpellings) {
			h.ServeHTTP(w, r)
			return
		}
		if len(set.in) > 0 || len(set.inQuery) > 0 {
			q := r.URL.Query()
			for k, vs := range q {
				for i, v := range vs {
					q[k][i] = applyRules(v, set.in)
					if src == "uni" {
						q[k][i] = feBack(q[k][i])
					}
				}
			}
			r.URL.RawQuery = q.Encode()
			if p := applyRules(r.URL.Path, set.in); p != r.URL.Path {
				r.URL.Path, r.URL.RawPath = p, ""
			}
			if r.Body != nil && r.Method != http.MethodGet {
				b, _ := io.ReadAll(r.Body)
				r.Body.Close()
				b = []byte(applyRules(string(b), set.in))
				r.Body = io.NopCloser(bytes.NewReader(b))
				r.ContentLength = int64(len(b))
			}
		}
		rec := &spellRecorder{h: http.Header{}, code: http.StatusOK}
		h.ServeHTTP(rec, r)
		body := rec.body.Bytes()
		if enc := rec.h.Get("Content-Encoding"); enc == "" {
			body = []byte(applyRules(string(body), set.out))
		}
		for k, v := range rec.h {
			if k != "Content-Length" {
				w.Header()[k] = v
			}
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(rec.code)
		w.Write(body)
	})
}

var _ = url.QueryEscape

// The servers, each with its own spelling.

func (e *Estate) Aria(idx int) http.Handler { return e.spellWrap("aria", idx, e.ariaBase(idx)) }
func (e *Estate) MDS(i int) http.Handler    { return e.spellWrap("mds", i, e.mdsBase(i)) }
func (e *Estate) Unisphere(idx int) http.Handler {
	return e.spellWrap("uni", idx, e.uni105Wrap(idx, e.unisphereFaults(idx)))
}
func (e *Estate) UCSCentral() http.Handler { return e.spellWrap("ucs", 0, e.ucsCentralBase()) }
func (e *Estate) PowerFlex(idx int) http.Handler {
	return e.spellWrap("pf", idx, e.pfPaths(e.powerFlexBase(idx)))
}
func (e *Estate) OpenShift(idx int) http.Handler {
	return e.spellWrap("ocp", idx, e.openShiftBase(idx))
}
func (e *Estate) Harvest(idx int) http.Handler {
	return e.spellWrap("harvest", idx, e.harvestBase(idx))
}
