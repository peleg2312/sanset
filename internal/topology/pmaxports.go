package topology

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
)

// PowerMax front-end ports that were not read (docs/vendor/powermax-e2e.md).
// Unisphere's port list (/systems/{id}/ports, else the classic
// sloprovisioning port list) is the only place SANset learns which WWPN is
// which FA port. When it answers nothing for an array, the SAN path, the
// array page and what-if lose the array port silently: a zoned target shows
// with no array, directors show 0 ports and "reboot director 1D" answers
// "unknown director". These say why instead.

// NotePortsUnread is the note on an array port SANset cannot name because
// the array's front-end port list was not read.
func NotePortsUnread(array string) string {
	return fmt.Sprintf("Unisphere did not list the front-end ports of array %s, so SANset cannot tell which FA port this WWPN is (see Settings > Sources)", array)
}

// pmaxPortsRead is the set of PowerMax arrays with at least one front-end
// port in the snapshot.
func (s *Snapshot) pmaxPortsRead(ctx context.Context) (map[string]bool, error) {
	have := map[string]bool{}
	err := s.each(ctx, "SELECT DISTINCT array FROM pmax_ports", func(rs *sql.Rows) error {
		var a string
		if err := rs.Scan(&a); err != nil {
			return err
		}
		have[a] = true
		return nil
	})
	return have, err
}

// PMaxPortsUnread says whether SANset has devices of a PowerMax array but
// none of its front-end ports.
func (s *Snapshot) PMaxPortsUnread(ctx context.Context, array string) bool {
	var vols, ports bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pmax_volumes WHERE array = ?1), EXISTS(SELECT 1 FROM pmax_ports WHERE array = ?1)`, array).Scan(&vols, &ports)
	return err == nil && vols && !ports
}

// notePortsUnread marks the unnamed PowerMax targets of paths to a device
// on an array whose port list was not read.
func notePortsUnread(rows []PathRow, have map[string]bool) {
	for i := range rows {
		r := &rows[i]
		if r.Platform != "powermax" || r.Array == "" || have[r.Array] || len(r.Targets) == 0 {
			continue
		}
		r.Targets = slices.Clone(r.Targets) // shared by the rows of one HBA
		for j := range r.Targets {
			if t := &r.Targets[j]; t.FEPort == "" && t.Vendor == "powermax" {
				t.Note = NotePortsUnread(r.Array)
			}
		}
	}
}
