package ucs

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Where a vHBA's WWPN lives in UCS (ucsmsdk and ucscsdk mometa, identical in
// both: AdaptorHostFcIf.wwn, VnicFc.addr, VnicFcIf.initiator, each
// "xx:xx:xx:xx:xx:xx:xx:xx" or "0"; VnicFc.addr also "derived" until a pool
// has assigned an address). The adaptor's wwn is what is logged in; vnicFc
// addr is the profile's address; vnicFcIf (the vHBA's VSAN membership, a child
// of vnicFc) carries it as initiator on versions that fill it. A server whose
// adaptor is not discovered yet, a Central that keeps no adaptor objects, or
// a pool-assigned address gives "derived", "0", "N/A" or nothing in one of
// them and the real WWPN in another, so every form is tried in order.

// vnicIndex holds the WWPN forms of the other classes, by vnicFc dn.
type vnicIndex struct {
	addr      map[string]string
	fi        map[string]string
	initiator map[string]string
	adaptor   map[string]string // adaptorHostFcIf wwn by its vnicDn (Manager only)
	adaptorFI map[string]string
	vsans     map[string]int // vnicFcIf vnet (the VSAN id) by vnicFc dn; -1 when its interfaces disagree
}

// loadVnicIndex reads vnicFc, vnicFcIf and (withAdaptor) adaptorHostFcIf.
// Best effort: a refused or absent class is left empty and said once.
func (c *Client) loadVnicIndex(ctx context.Context, s *Session, withAdaptor bool) *vnicIndex {
	x := &vnicIndex{addr: map[string]string{}, fi: map[string]string{}, initiator: map[string]string{}, adaptor: map[string]string{}, adaptorFI: map[string]string{}, vsans: map[string]int{}}
	read := func(class string, each func(m mo)) {
		ms, err := s.Resolve(ctx, class)
		if err != nil {
			if ctx.Err() == nil && !errors.Is(err, ErrClassAbsent) {
				c.issue("class_refused", c.src.Name, fmt.Sprintf("%s refused (%v): the vHBA WWPNs UCS gave in other classes are tried without it", class, err))
			}
			return
		}
		for _, m := range ms {
			each(m)
		}
	}
	read("vnicFc", func(m mo) {
		x.addr[m.get("dn")] = m.get("addr")
		x.fi[m.get("dn")] = m.get("switchId")
	})
	read("vnicFcIf", func(m mo) {
		dn := m.get("dn")
		if i := strings.LastIndex(dn, "/if-"); i > 0 {
			dn = dn[:i]
		}
		if w, _ := usableWWPN(m.get("initiator")); w != "" {
			x.initiator[dn] = w
		}
		if v := vsanID(m.getAny("vnet", "operVnet")); v > 0 {
			if old, had := x.vsans[dn]; had && old != v {
				x.vsans[dn] = -1
			} else {
				x.vsans[dn] = v
			}
		}
	})
	if withAdaptor {
		read("adaptorHostFcIf", func(m mo) {
			if vn := m.get("vnicDn"); vn != "" {
				x.adaptor[vn] = m.get("wwn")
				x.adaptorFI[vn] = m.get("switchId")
			}
		})
	}
	return x
}

// wwpn gives the first readable WWPN of a vHBA from the other classes and
// where it came from; "" when none is.
func (x *vnicIndex) wwpn(vnicDn string) (w, from string) {
	if x == nil {
		return "", ""
	}
	for _, c := range []struct{ from, raw string }{
		{"adaptorHostFcIf wwn", x.adaptor[vnicDn]},
		{"vnicFc addr", x.addr[vnicDn]},
		{"vnicFcIf initiator", x.initiator[vnicDn]},
	} {
		if w, _ := usableWWPN(c.raw); w != "" {
			return w, c.from
		}
	}
	return "", ""
}

// side gives the FI (A or B) the other classes say, "" when none does.
func (x *vnicIndex) side(vnicDn string) string {
	if x == nil {
		return ""
	}
	for _, raw := range []string{x.fi[vnicDn], x.adaptorFI[vnicDn]} {
		if f := strings.ToUpper(strings.TrimSpace(raw)); f == "A" || f == "B" {
			return f
		}
	}
	return ""
}

// key names a vHBA: its WWPN, or (no WWPN readable anywhere) its service
// profile, vHBA name and FI side.
func (v VHBA) key() string {
	if v.WWPN != "" {
		return v.WWPN
	}
	return "~" + v.Profile + "|" + v.Name + "|" + v.FI
}

// vsan is the vHBA's VSAN id from vnicFcIf (by vnicFc dn); 0 when not read
// or its interfaces name two VSANs.
func (x *vnicIndex) vsan(vnicDn string) (int, string) {
	if x == nil || x.vsans[vnicDn] <= 0 {
		return 0, ""
	}
	return x.vsans[vnicDn], "vnicFcIf vnet"
}

// vsanID reads a VSAN id (1..4094); 0 for anything else ("", "0", "default").
func vsanID(s string) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 1 || n > 4094 {
		return 0
	}
	return n
}
