package topology

import (
	"context"
	"database/sql"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// Unread arrays and clusters: ones a source says exist but whose devices
// SANset has not read (a PowerMax array whose volume read failed with no
// earlier good copy, one the account has no role on, a NetApp cluster Harvest
// sends series for but no LUN labels). They used to be in no table at all, so
// the arrays list and /api/arrays/<id> did not know them while ESXi hosts saw
// their devices. Add-only tables, no schema bump: a snapshot built before
// them has neither (hasTable false: nothing unread to show).

// unreadSchema: arrays_unread is one row per unread array or cluster.
// state: powermax failed | not_registered | pending; ontap no_inventory.
// since is RFC 3339 (” when unknown). lun_unread links a device ESXi (or
// OpenShift) sees to its unread array, by NAA: the PowerMax NAA carries the
// array serial (naa.60000970 + serial), so the device page can say "array
// 000120000022, not read" rather than "unknown array". lun_id is luns.id.
const unreadSchema = `
CREATE TABLE arrays_unread (platform TEXT NOT NULL, array TEXT NOT NULL, source TEXT NOT NULL, state TEXT NOT NULL,
  reason TEXT NOT NULL, since TEXT NOT NULL DEFAULT '', PRIMARY KEY (platform, array)) WITHOUT ROWID;
CREATE TABLE lun_unread (lun_id INTEGER PRIMARY KEY, platform TEXT NOT NULL, array TEXT NOT NULL);
CREATE INDEX lun_unread_array ON lun_unread(platform, array);
`

// Issue kinds for unread arrays and clusters.
const (
	IssueArrayUnread   = "array_unread"
	IssueClusterUnread = "cluster_unread"
)

// buildUnread stores the unread arrays and clusters of the inventories, as
// arrays_unread rows, issues (array_unread, cluster_unread; not for
// "pending", which is only a read still in progress) and lun_unread links.
func buildUnread(w *writer, in Inputs, lunID map[string]int64) {
	read := map[string]bool{} // arrays some server reads
	for _, inv := range in.PowerMax {
		for _, a := range inv.Arrays {
			read[a.Array] = true
		}
	}
	type row struct{ src, state, reason, since string }
	unread := map[string]row{}
	for _, inv := range in.PowerMax {
		for _, u := range inv.Unread {
			if read[u.Array] {
				continue // another server reads it
			}
			since := ""
			if !u.Since.IsZero() {
				since = u.Since.UTC().Format(time.RFC3339)
			}
			if old, ok := unread[u.Array]; ok && old.state != unisphere.UnreadPending && u.State == unisphere.UnreadPending {
				continue
			}
			unread[u.Array] = row{inv.Source, u.State, u.Reason, since}
		}
	}
	names := make([]string, 0, len(unread))
	for a := range unread {
		names = append(names, a)
	}
	sort.Strings(names)
	for _, a := range names {
		r := unread[a]
		w.exec("INSERT INTO arrays_unread(platform,array,source,state,reason,since) VALUES(?,?,?,?,?,?)", PlatPowerMax, a, r.src, r.state, r.reason, r.since)
		if r.state != unisphere.UnreadPending {
			w.issue(IssueArrayUnread, "", a, "PowerMax array "+a+" is listed by Unisphere "+r.src+" but its devices were not read: "+r.reason+". Its devices show as unread, not absent")
		}
	}
	if in.ONTAP != nil {
		for _, u := range in.ONTAP.Unread {
			if _, ok := unreadONTAPKnown(in.ONTAP, u); ok {
				continue
			}
			since := ""
			if !u.Since.IsZero() {
				since = u.Since.UTC().Format(time.RFC3339)
			}
			w.exec("INSERT OR IGNORE INTO arrays_unread(platform,array,source,state,reason,since) VALUES(?,?,?,?,?,?)", PlatONTAP, u.Cluster, "harvest", u.State, u.Reason, since)
			w.issue(IssueClusterUnread, "", u.Cluster, u.Reason)
		}
	}
	// Devices of unread PowerMax arrays link to the array by NAA.
	naas := make([]string, 0, len(lunID))
	for naa := range lunID {
		naas = append(naas, naa)
	}
	sort.Strings(naas)
	for _, naa := range naas {
		if a, _, ok := pmaxFromNAA(naa); ok {
			if _, un := unread[a]; un {
				w.exec("INSERT OR IGNORE INTO lun_unread(lun_id,platform,array) VALUES(?,?,?)", lunID[naa], PlatPowerMax, a)
			}
		}
	}
}

// unreadONTAPKnown: a cluster that has an inventory after all is not unread.
func unreadONTAPKnown(inv *ontap.Inventory, u ontap.UnreadCluster) (string, bool) {
	for _, c := range inv.Clusters() {
		if c == u.Cluster {
			return c, true
		}
	}
	return "", false
}

// ArrayUnread is one unread array or cluster (arrays_unread).
type ArrayUnread struct {
	Platform string // powermax | ontap
	Array    string // PowerMax serial or NetApp cluster
	Source   string // Unisphere source, or "harvest"
	State    string // failed | not_registered | pending | no_inventory
	Reason   string
	Since    string `json:",omitempty"` // RFC 3339
}

// UnreadArrays lists the arrays and clusters sources list but SANset could
// not read, sorted by platform and name. None from a snapshot built before.
func (s *Snapshot) UnreadArrays(ctx context.Context) ([]ArrayUnread, error) {
	if !s.hasTable(ctx, "arrays_unread") {
		return nil, nil
	}
	var out []ArrayUnread
	err := s.each(ctx, "SELECT platform, array, source, state, reason, since FROM arrays_unread ORDER BY platform, array", func(rs *sql.Rows) error {
		var u ArrayUnread
		if err := rs.Scan(&u.Platform, &u.Array, &u.Source, &u.State, &u.Reason, &u.Since); err != nil {
			return err
		}
		out = append(out, u)
		return nil
	})
	return out, err
}

// UnreadArrayOf says which unread array a device (luns.id) belongs to;
// ok false when the device's array is read, or not known to be unread.
func (s *Snapshot) UnreadArrayOf(ctx context.Context, lunID int64) (u ArrayUnread, ok bool, err error) {
	if !s.hasTable(ctx, "lun_unread") {
		return u, false, nil
	}
	err = s.db.QueryRowContext(ctx, `SELECT a.platform, a.array, a.source, a.state, a.reason, a.since
FROM lun_unread l JOIN arrays_unread a ON a.platform = l.platform AND a.array = l.array WHERE l.lun_id = ?`, lunID).
		Scan(&u.Platform, &u.Array, &u.Source, &u.State, &u.Reason, &u.Since)
	if err == sql.ErrNoRows {
		return u, false, nil
	}
	return u, err == nil, err
}

// markUnread sets NotRead on the rows (aligned with ids, luns.id) whose device
// belongs to an unread array.
func (s *Snapshot) markUnread(ctx context.Context, rows []LUNRow, ids []int64) error {
	if len(ids) == 0 || !s.hasTable(ctx, "lun_unread") {
		return nil
	}
	pos := make(map[int64]int, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		pos[id], args[i] = i, id
	}
	return s.each(ctx, `SELECT l.lun_id, a.platform, a.array, a.source, a.state, a.reason, a.since
FROM lun_unread l JOIN arrays_unread a ON a.platform = l.platform AND a.array = l.array WHERE l.lun_id IN (?`+strings.Repeat(",?", len(ids)-1)+")", func(rs *sql.Rows) error {
		var id int64
		var u ArrayUnread
		if err := rs.Scan(&id, &u.Platform, &u.Array, &u.Source, &u.State, &u.Reason, &u.Since); err != nil {
			return err
		}
		rows[pos[id]].NotRead = &u
		return nil
	}, args...)
}

// UnreadLUN is one device (ESXi or OpenShift) of an unread array.
type UnreadLUN struct {
	NAA                    string
	Kind                   string
	SizeBytes              int64
	Hosts, Datastores, VMs int
	DatastoreNames         string `json:",omitempty"`
}

// UnreadArrayDetail is what is known of an unread array from the other side:
// the devices ESXi and OpenShift see that point at it, and the hosts using them.
type UnreadArrayDetail struct {
	LUNs       []UnreadLUN // at most max, biggest host count first
	LUNsTotal  int
	Hosts      []ArrayHost
	HostsTotal int
}

// UnreadArrayDetail reads the known side of an unread array (lun_unread).
func (s *Snapshot) UnreadArrayDetail(ctx context.Context, platform, array string, max int) (*UnreadArrayDetail, error) {
	d := &UnreadArrayDetail{LUNs: []UnreadLUN{}, Hosts: []ArrayHost{}}
	if !s.hasTable(ctx, "lun_unread") {
		return d, nil
	}
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM lun_unread WHERE platform = ? AND array = ?", platform, array).Scan(&d.LUNsTotal); err != nil {
		return nil, err
	}
	err := s.each(ctx, `SELECT l.naa, l.kind, l.size_bytes, l.host_count, l.datastore_count, l.vm_count,
  COALESCE((SELECT group_concat(name, ', ') FROM (SELECT DISTINCT d.name FROM ds_devices dd JOIN datastores d ON d.id = dd.ds_id WHERE dd.naa = l.naa LIMIT 3)),'')
FROM lun_unread u JOIN luns l ON l.id = u.lun_id WHERE u.platform = ?1 AND u.array = ?2 ORDER BY l.host_count DESC, l.naa LIMIT ?3`, func(rs *sql.Rows) error {
		var x UnreadLUN
		if err := rs.Scan(&x.NAA, &x.Kind, &x.SizeBytes, &x.Hosts, &x.Datastores, &x.VMs, &x.DatastoreNames); err != nil {
			return err
		}
		d.LUNs = append(d.LUNs, x)
		return nil
	}, platform, array, max)
	if err != nil {
		return nil, err
	}
	per := map[int64]int{}
	err = s.each(ctx, `SELECT hl.host_id, count(*) FROM lun_unread u JOIN host_luns hl ON hl.lun_id = u.lun_id WHERE u.platform = ?1 AND u.array = ?2 GROUP BY hl.host_id`, func(rs *sql.Rows) error {
		var id int64
		var c int
		if err := rs.Scan(&id, &c); err != nil {
			return err
		}
		per[id] = c
		return nil
	}, platform, array)
	if err != nil || len(per) == 0 {
		return d, err
	}
	err = s.each(ctx, `SELECT h.id, c.name, h.name, COALESCE(h.cluster,'') FROM hosts h JOIN vcenters c ON c.id = h.vc_id`, func(rs *sql.Rows) error {
		var id int64
		var h ArrayHost
		if err := rs.Scan(&id, &h.VC, &h.Host, &h.Cluster); err != nil {
			return err
		}
		if c, ok := per[id]; ok {
			h.LUNs = c
			d.Hosts = append(d.Hosts, h)
		}
		return nil
	})
	sort.Slice(d.Hosts, func(i, j int) bool {
		a, b := d.Hosts[i], d.Hosts[j]
		if a.LUNs != b.LUNs {
			return a.LUNs > b.LUNs
		}
		return a.VC+"/"+a.Host < b.VC+"/"+b.Host
	})
	d.HostsTotal = len(d.Hosts)
	return d, err
}
