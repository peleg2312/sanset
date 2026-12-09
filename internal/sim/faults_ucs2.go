package sim

import (
	"bytes"
	"fmt"
	"regexp"
)

// UCS Central site faults, round 2 (docs/ucs.md, docs/simulation.md).
const (
	// FaultUCSBadXML: computeSystem answers with an ISO-8859-1 declaration
	// and descriptions holding a Latin-1 byte, a control character and
	// &nbsp;; adaptorHostFcIf rows carry a Latin-1 description too.
	FaultUCSBadXML = "ucs-bad-xml"
	// FaultUCSDomainStates: after the first read, ucs-02 is
	// "lost-visibility" with no name and no vHBAs; one more domain
	// (sys-1900) is registered with no vHBAs or uplinks, as an
	// Intersight-managed one, named "UCS-01": ucs-01 in another case.
	FaultUCSDomainStates = "ucs-domain-states"
	// FaultUCSDupVHBAs: every 5th adaptorHostFcIf row is answered twice,
	// the copy on another blade with no profile (a profile moving).
	FaultUCSDupVHBAs = "ucs-dup-vhbas"
)

func init() {
	FaultModes = append(FaultModes, FaultUCSBadXML, FaultUCSDomainStates, FaultUCSDupVHBAs)
}

var (
	ucsSystemRow = regexp.MustCompile(`<computeSystem dn="compute/sys-(\d+)" id="\d+" name="([^"]*)"`)
	ucsSys1002   = regexp.MustCompile(`<adaptorHostFcIf dn="compute/sys-1002/[^>]*/>`)
	ucsAdaptor   = regexp.MustCompile(`<adaptorHostFcIf dn="(compute/sys-\d+/)[^"]*(/adaptor-[^"]*)"([^>]*) vnicDn="[^"]*"([^>]*)/>`)
)

// ucsCentralRewrite2 changes a finished class answer for the round 2 faults.
func (e *Estate) ucsCentralRewrite2(b *bytes.Buffer, class string) {
	out := b.Bytes()
	if e.Fault(FaultUCSDomainStates) {
		ucsSims.Lock()
		later := e.ucsState().systems > 1
		ucsSims.Unlock()
		switch {
		case class == "computeSystem":
			out = ucsSystemRow.ReplaceAllFunc(out, func(m []byte) []byte {
				sm := ucsSystemRow.FindSubmatch(m)
				if string(sm[1]) == "1002" && later {
					return []byte(`<computeSystem dn="compute/sys-1002" id="1002" name="" operState="lost-visibility"`)
				}
				return m
			})
			out = bytes.Replace(out, ucsFaultsClosed, []byte(`<computeSystem dn="compute/sys-1900" id="1900" name="UCS-01" operState="ok"/></outConfigs>`), 1)
		case class == "adaptorHostFcIf" && later:
			out = ucsSys1002.ReplaceAll(out, nil)
		}
	}
	if e.Fault(FaultUCSDupVHBAs) && class == "adaptorHostFcIf" {
		i := 0
		out = ucsAdaptor.ReplaceAllFunc(out, func(m []byte) []byte {
			i++
			if i%5 != 0 {
				return m
			}
			sm := ucsAdaptor.FindSubmatch(m)
			dup := fmt.Sprintf(`<adaptorHostFcIf dn="%schassis-9/blade-8%s"%s vnicDn=""%s/>`, sm[1], sm[2], sm[3], sm[4])
			return append([]byte(dup), m...)
		})
	}
	if e.Fault(FaultUCSBadXML) {
		switch class {
		case "computeSystem":
			out = bytes.ReplaceAll(out, []byte(` address="`), []byte(" descr=\"Salle serveurs \xe9tage 2\x01 a&nbsp;b\" address=\""))
			out = append([]byte(`<?xml version="1.0" encoding="ISO-8859-1"?>`), out...)
		case "adaptorHostFcIf":
			out = bytes.ReplaceAll(out, []byte(` operState="`), []byte(" descr=\"r\xe9seau\" operState=\""))
		}
	}
	out = bytes.Clone(out)
	b.Reset()
	b.Write(out)
}
