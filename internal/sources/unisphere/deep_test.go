package unisphere

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
)

func loadCat(t *testing.T, f string) CategoryMetrics {
	t.Helper()
	b, err := os.ReadFile("testdata/" + f)
	if err != nil {
		t.Fatal(err)
	}
	var m CategoryMetrics
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func byKey(s []metrics.Sample) map[string]float64 {
	out := map[string]float64{}
	for _, x := range s {
		id := sampleLabel(x, "id")
		out[x.Name+"/"+id] = x.Value
	}
	return out
}

// The diagnosis' PowerMax fields (PyU4V 10.5 names) parse from each category,
// alternative spellings included; unreadable values are left out.
func TestDeepParse(t *testing.T) {
	sg := byKey(sgDeepSamples("u4p", "000120000001", loadCat(t, "perf_StorageGroup_deep.json"), time.Time{}))
	be, _ := pickSamples("u4p", "000120000001", "id", BEDirKeys, loadCat(t, "perf_BEDirector.json"), time.Time{})
	dg, _ := pickSamples("u4p", "000120000001", "id", DiskGroupKeys, loadCat(t, "perf_DiskGroup.json"), time.UnixMilli(1765087200000))
	rd, _ := pickSamples("u4p", "000120000001", "id", RDFDirKeys, loadCat(t, "perf_RDFDirector.json"), time.Time{})
	ar := byKey(deepPick("u4p", "000120000001", "Array", loadCat(t, "perf_Array_deep.json"), time.Time{}))
	tests := []struct {
		got  map[string]float64
		key  string
		want float64
		ok   bool
	}{
		{sg, "sanset_powermax_storage_group_read_hit_percent/SG_APP01", 25, true},
		{sg, "sanset_powermax_storage_group_read_hit_percent/SG_DB01", 90, true}, // HostReadHits / HostReads
		{sg, "sanset_powermax_storage_group_read_miss_response_time/SG_APP01", 6.4, true},
		{sg, "sanset_powermax_storage_group_qos_delay_per_io/SG_DB01", 3.1, true}, // second spelling
		{sg, "sanset_powermax_storage_group_write_paced_delay/SG_APP01", 2.5, true},
		{sg, "sanset_powermax_storage_group_wp_count/SG_APP01", 48000, true},
		{sg, "sanset_powermax_storage_group_max_wp_threshold/SG_APP01", 50000, true},
		{sg, "sanset_powermax_storage_group_compressed_percent/SG_APP01", 62, true},
		{sg, "sanset_powermax_storage_group_read_miss_response_time/SG_DB01", 0, false},
		{byKey(be), "sanset_powermax_be_director_percent_busy/DN-1C", 88.5, true},
		{byKey(be), "sanset_powermax_be_director_compressed_reqs/DN-1C", 33600, true},
		{byKey(be), "sanset_powermax_be_director_percent_busy/DN-2C", 0, false}, // "N/A"
		{byKey(be), "sanset_powermax_be_director_reqs/DN-2C", 12000, true},      // IOs when Reqs is not sent
		{byKey(dg), "sanset_powermax_disk_group_response_time/1", 5.8, true},
		{byKey(rd), "sanset_powermax_rdf_director_percent_busy/RF-1E", 91, true},
		{byKey(rd), "sanset_powermax_rdf_director_io_service_time/RF-1E", 3.2, true},
		{ar, "sanset_powermax_array_system_wp_events/000120000001", 37, true},
		{ar, "sanset_powermax_array_system_max_wp_limit/000120000001", 3e6, true},
	}
	for _, tc := range tests {
		v, ok := tc.got[tc.key]
		if ok != tc.ok || v != tc.want {
			t.Errorf("%s = %v (%v), want %v (%v)", tc.key, v, ok, tc.want, tc.ok)
		}
	}
	if len(dg) != 3 {
		t.Errorf("disk group after the first interval: %d samples, want 3", len(dg))
	}
}

// Deep StorageGroup fields are decoded but never stored under their raw
// names, and the classic API is never asked for them.
func TestDeepOnlyFields(t *testing.T) {
	m := loadCat(t, "perf_StorageGroup_deep.json")
	s, _ := toSamples("u4p", "000120000001", "StorageGroup", m, time.Time{})
	for _, x := range s {
		if strings.Contains(x.Name, "read_hit") || strings.Contains(x.Name, "paced") || strings.Contains(x.Name, "qos") || strings.Contains(x.Name, "wp_count") {
			t.Errorf("raw deep field stored: %s", x.Name)
		}
	}
	if !keepField("StorageGroup", "PercentReadHit") || !keepField("StorageGroup", "hostreadhits") || !keepField("FEPort", "AvgIOSize") {
		t.Error("deep fields not decoded")
	}
	for _, n := range classicMetricNames("StorageGroup", false) {
		if deepOnly("StorageGroup", n) {
			t.Errorf("classic asks %s", n)
		}
	}
	found, missing := deepFields("StorageGroup", loadCat(t, "perf_StorageGroup.json"))
	if len(found) != 0 || len(missing) != len(SGDeepKeys) {
		t.Errorf("field check on a KPI-only answer: found %v missing %v", found, missing)
	}
}

func TestDeepRefusedForADay(t *testing.T) {
	if !deepOn("s1", "A1", "DiskGroup") {
		t.Fatal("off before any answer")
	}
	deepNoteErr("s1", "A1", "DiskGroup", &httpx.StatusError{Code: 400})
	if deepOn("s1", "A1", "DiskGroup") || !deepOn("s1", "A2", "DiskGroup") {
		t.Error("a 400 on A1 must stop DiskGroup on A1 only")
	}
	deepNoteErr("s1", "A1", "BEDirector", &httpx.StatusError{Code: 503})
	if !deepOn("s1", "A1", "BEDirector") {
		t.Error("a 503 is busy, not refused")
	}
}
