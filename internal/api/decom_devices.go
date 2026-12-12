package api

// GET /api/arrays/{name}/decommission/devices: every device of an array's
// decommission check, paged, filtered by I/O and text, or as one CSV file
// (format=csv). The check itself sends the first 500 devices only; an array
// of 12,034 devices showed "First 500 of 12,034." with no way to see or
// export the rest (UX audit F50).

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// decomDevPage is one page of the devices.
type decomDevPage struct {
	Rows   []DecomDev
	Total  int // devices that match the filters
	All    int // devices of the array
	Offset int
}

// decomDevMatch says whether a device passes the I/O filter (busy, quiet,
// idle, other: short or no data) and the text filter.
func decomDevMatch(d DecomDev, ioF, q string) bool {
	switch ioF {
	case "":
	case "other":
		if d.IO != ioShort && d.IO != ioNoData {
			return false
		}
	default:
		if d.IO != ioF {
			return false
		}
	}
	if q == "" {
		return true
	}
	hay := strings.ToLower(strings.Join(append(append([]string{d.Ref, d.NAA, d.Owner, d.Cluster, d.OCP}, d.Groups...), d.Datastores...), " "))
	return strings.Contains(hay, q)
}

func (s *Server) arrayDecomDevices(w http.ResponseWriter, r *http.Request) {
	ref, err := s.Snaps.Acquire()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	defer ref.Release()
	v := r.URL.Query()
	resp, err := s.Decommission(r.Context(), ref.Snap, r.PathValue("name"), v.Get("platform"))
	if err != nil {
		var nf notFoundErr
		if errors.As(err, &nf) {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	all := resp.allDevices
	if all == nil {
		all = resp.Devices
	}
	ioF, q := v.Get("io"), strings.ToLower(strings.TrimSpace(v.Get("q")))
	rows := make([]DecomDev, 0, len(all))
	for _, d := range all {
		if decomDevMatch(d, ioF, q) {
			rows = append(rows, d)
		}
	}
	if v.Get("format") == "csv" {
		writeDecomCSV(w, resp, rows)
		return
	}
	off, _ := strconv.Atoi(v.Get("offset"))
	off = min(max(off, 0), len(rows))
	lim := 100
	if n, err := strconv.Atoi(v.Get("limit")); err == nil && n > 0 {
		lim = min(n, 1000)
	}
	writeJSON(w, decomDevPage{Rows: rows[off:min(off+lim, len(rows))], Total: len(rows), All: len(all), Offset: off})
}

// writeDecomCSV writes every matching device as CSV (UTF-8 BOM and CRLF, as the list CSVs).
func writeDecomCSV(w http.ResponseWriter, resp *DecomResp, rows []DecomDev) {
	h := w.Header()
	h.Set("Content-Type", "text/csv; charset=utf-8")
	h.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, csvFileName("decommission-"+resp.Name, "", time.Now())))
	h.Set("Cache-Control", "no-store")
	io.WriteString(w, "\ufeff")
	cw := csv.NewWriter(w)
	cw.UseCRLF = true
	cw.Write([]string{"Device", "NAA", "Groups", "Size GB", "I/O", "Days idle", "Peak IOPS", "I/O from", "ESXi hosts", "VMs", "OpenShift PVs", "Masked", "Datastores", "Cluster", "Owner"})
	for _, d := range rows {
		days, peak := "", ""
		if d.DaysIdle != nil {
			days = strconv.Itoa(*d.DaysIdle)
		}
		if d.PeakIOPS != nil {
			peak = strconv.FormatFloat(*d.PeakIOPS, 'f', 1, 64)
		}
		// csvCell as the other CSVs: a digit-only device id ("00123") or NAA keeps
		// its zeros and digits in Excel, and a name starting with = + - @ stays text.
		rec := []string{d.Ref, d.NAA, strings.Join(d.Groups, " "), strconv.FormatFloat(float64(d.Bytes)/(1<<30), 'f', 1, 64), d.IO, days, peak, d.IOScope,
			strconv.Itoa(d.Hosts), strconv.Itoa(d.VMs), strconv.Itoa(d.PVs), strconv.Itoa(d.Masked), strings.Join(d.Datastores, " "), d.Cluster, d.Owner}
		for i, c := range rec {
			rec[i] = csvCell(c)
		}
		cw.Write(rec)
	}
	cw.Flush()
}
