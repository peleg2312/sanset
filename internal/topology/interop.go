package topology

import (
	"context"
	"database/sql"
	"sort"
	"strconv"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// What the interop (HCL) check needs of every ESXi host, read from the
// snapshot only (docs/interop.md): the HBAs with model, driver and firmware
// (kuparashit esx export), the ESXi build and host-level HBA driver (the
// versions table), the UCS domain and server its vHBAs belong to (UCS), and
// the arrays and switches it uses: arrays whose LUNs it sees, PowerMax
// arrays whose initiator groups hold its WWPNs, ONTAP clusters whose igroups
// do, PowerFlex systems with an SDC on it, MDS switches its HBAs log in to.

// InteropHBA is one host HBA; "" = not in the export.
type InteropHBA struct {
	WWPN, Model, Driver, Firmware string
}

// InteropHost is one host's stack.
type InteropHost struct {
	VC, Name, Cluster string
	ESXi              string // versions table ("" = the export has no build)
	HostDriver        string // the host-level HBA driver field, when the export has one
	HBAs              []InteropHBA
	UCSDomain         string
	UCSServer         string
	PowerMax          []string // array ids
	ONTAP             []string // cluster names
	PowerFlex         []string // system names
	Switches          []string
}

// UCSRelease is a UCS domain's version as the topology recorded it. Direct
// says it was read from the domain's own UCS Manager; read through UCS
// Central, the version is Central's, not the domain's release.
type UCSRelease struct {
	Version string
	Direct  bool
}

// InteropHosts lists every host's stack, sorted by vCenter and name.
func (s *Snapshot) InteropHosts(ctx context.Context) ([]InteropHost, map[string]UCSRelease, error) {
	type hk = int64
	hosts := map[hk]*InteropHost{}
	var order []hk
	err := s.each(ctx, `SELECT h.id, c.name, h.name, COALESCE(h.cluster,'') FROM hosts h JOIN vcenters c ON c.id = h.vc_id ORDER BY c.name, h.name`, func(rs *sql.Rows) error {
		var id int64
		h := &InteropHost{}
		if err := rs.Scan(&id, &h.VC, &h.Name, &h.Cluster); err != nil {
			return err
		}
		hosts[id] = h
		order = append(order, id)
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	byRef := map[string]*InteropHost{}
	for _, h := range hosts {
		byRef["host:"+ref(h.VC, h.Name)] = h
	}
	ucsRel := map[string]UCSRelease{}
	if s.hasTable(ctx, "versions") {
		err = s.each(ctx, `SELECT ref, component, version, place FROM versions WHERE kind IN ('host','ucs')`, func(rs *sql.Rows) error {
			var r, comp, ver, place string
			if err := rs.Scan(&r, &comp, &ver, &place); err != nil {
				return err
			}
			if strings.HasPrefix(r, "ucs:") {
				ucsRel[strings.TrimPrefix(r, "ucs:")] = UCSRelease{Version: ver, Direct: place == ""}
				return nil
			}
			h := byRef[r]
			if h == nil {
				return nil
			}
			switch comp {
			case CompESXi:
				h.ESXi = ver
			case CompHBADriver:
				h.HostDriver = ver
			}
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
	}
	// HBAs: every WWPN of the host, with its details when the export has them.
	byWWPN := map[string][]int64{}
	info := map[string]InteropHBA{} // host id/wwpn
	err = s.each(ctx, `SELECT host_id, wwpn, model, driver, firmware FROM hba_info`, func(rs *sql.Rows) error {
		var id int64
		var b InteropHBA
		if err := rs.Scan(&id, &b.WWPN, &b.Model, &b.Driver, &b.Firmware); err != nil {
			return err
		}
		info[strconv.FormatInt(id, 10)+"/"+b.WWPN] = b
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	err = s.each(ctx, `SELECT host_id, wwpn FROM hbas ORDER BY host_id, wwpn`, func(rs *sql.Rows) error {
		var id int64
		var w string
		if err := rs.Scan(&id, &w); err != nil {
			return err
		}
		h := hosts[id]
		if h == nil {
			return nil
		}
		b, ok := info[strconv.FormatInt(id, 10)+"/"+w]
		if !ok {
			b = InteropHBA{WWPN: w}
		}
		h.HBAs = append(h.HBAs, b)
		byWWPN[w] = append(byWWPN[w], id)
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	addTo := func(w string, f func(*InteropHost)) {
		for _, id := range byWWPN[kuparashit.NormWWPN(w)] {
			if h := hosts[id]; h != nil {
				f(h)
			}
		}
	}
	addUniq := func(list *[]string, v string) {
		for _, x := range *list {
			if x == v {
				return
			}
		}
		*list = append(*list, v)
	}
	err = s.each(ctx, `SELECT wwpn, domain, COALESCE(server,'') FROM ucs_vhbas`, func(rs *sql.Rows) error {
		var w, dom, srv string
		if err := rs.Scan(&w, &dom, &srv); err != nil {
			return err
		}
		addTo(w, func(h *InteropHost) {
			if h.UCSDomain == "" {
				h.UCSDomain, h.UCSServer = dom, srv
			}
		})
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	err = s.each(ctx, `SELECT DISTINCT wwpn, array FROM pmax_ig_wwpns`, func(rs *sql.Rows) error {
		var w, a string
		if err := rs.Scan(&w, &a); err != nil {
			return err
		}
		addTo(w, func(h *InteropHost) { addUniq(&h.PowerMax, a) })
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	if s.hasTable(ctx, "ontap_igroups") {
		err = s.each(ctx, `SELECT DISTINCT initiator, cluster FROM ontap_igroups WHERE initiator <> ''`, func(rs *sql.Rows) error {
			var w, c string
			if err := rs.Scan(&w, &c); err != nil {
				return err
			}
			addTo(w, func(h *InteropHost) { addUniq(&h.ONTAP, c) })
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
	}
	// The arrays whose LUNs the host sees (with or without a masking view SANset read).
	err = s.each(ctx, `WITH a AS (SELECT DISTINCT lun_id, 'powermax' k, array n FROM pmax_volumes WHERE lun_id IS NOT NULL
  UNION SELECT DISTINCT lun_id, 'ontap', cluster FROM ontap_luns WHERE lun_id IS NOT NULL
  UNION SELECT DISTINCT lun_id, 'powerflex', system FROM pflex_volumes WHERE lun_id IS NOT NULL)
SELECT DISTINCT hl.host_id, a.k, a.n FROM a JOIN host_luns hl ON hl.lun_id = a.lun_id`, func(rs *sql.Rows) error {
		var id int64
		var k, n string
		if err := rs.Scan(&id, &k, &n); err != nil {
			return err
		}
		h := hosts[id]
		if h == nil {
			return nil
		}
		switch k {
		case "powermax":
			addUniq(&h.PowerMax, n)
		case "ontap":
			addUniq(&h.ONTAP, n)
		default:
			addUniq(&h.PowerFlex, n)
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	err = s.each(ctx, `SELECT DISTINCT host_id, system FROM pflex_sdcs WHERE host_id IS NOT NULL`, func(rs *sql.Rows) error {
		var id int64
		var sys string
		if err := rs.Scan(&id, &sys); err != nil {
			return err
		}
		if h := hosts[id]; h != nil {
			addUniq(&h.PowerFlex, sys)
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	err = s.each(ctx, `SELECT wwpn, switch FROM wwpn_hop`, func(rs *sql.Rows) error {
		var w, sw string
		if err := rs.Scan(&w, &sw); err != nil {
			return err
		}
		addTo(w, func(h *InteropHost) { addUniq(&h.Switches, sw) })
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	out := make([]InteropHost, 0, len(order))
	for _, id := range order {
		h := hosts[id]
		for _, l := range [][]string{h.PowerMax, h.ONTAP, h.PowerFlex, h.Switches} {
			sort.Strings(l)
		}
		out = append(out, *h)
	}
	return out, ucsRel, nil
}
