// Package unisphere reads PowerMax inventory and performance from Unisphere
// for PowerMax. It uses the enhanced API (/univmax/rest/v1, Unisphere 10.1+)
// with select so only the fields SANset needs cross the wire. GET only.
package unisphere

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/probe"
	"github.com/peleg2312/sanset/internal/sched"
	"github.com/peleg2312/sanset/internal/sources"
)

// Client talks to one Unisphere server.
type Client struct {
	src  config.Source
	http *httpx.Client
	pw   string
	// kpiOnly: this server refused metric_type=All with 400 (older
	// Unisphere); ask without it.
	kpiOnly atomic.Bool
	// noSGReduction: this server refused the data-reduction select fields of
	// the storage-group list with 400; the plain id list is read (reduction.go).
	noSGReduction atomic.Bool
	// classicMasking: this server has no enhanced masking-views object (404);
	// masking is read through /sloprovisioning (masking.go).
	classicMasking atomic.Bool
	// volInfo: which attributes the last volume answer had and where its
	// NAAs came from (VolumeInfo), for the probe.
	volInfo atomic.Pointer[string]
	// volBad: what the last volume answer had that SANset could not read
	// (volBad.String), "" when none; for the probe.
	volBad atomic.Pointer[string]
	// volSel: the volume select that worked after a refused one ("" = no
	// select); nil until a select was refused (inventory.go Volumes).
	volSel atomic.Pointer[string]
	// ports: classic per-port details between hours (feports.go);
	// portInfo: array -> where its front-end ports came from, for the probe.
	ports portCache
	// sels: selects that worked after a 400 (per array, one hour); learn: paths
	// this server answered "not here" for (site303.go).
	sels, learn learned
	portInfo    sync.Map
	// api: the REST version in classic paths (sweep.go); cvol: classic
	// device details kept between hours.
	api  atomic.Pointer[string]
	cvol classicVolCache
	// perfEnhOK: an enhanced performance read worked on this server, so a
	// missing path of one array is that array's, not the version's.
	perfEnhOK atomic.Bool
	// perfPos: where the classic per-instance reads of a category resume.
	perfCur sync.Mutex
	perfPos map[string]int
	// vers: the REST versions this server named (api_version first, then
	// supported_api_versions), for reads that try another version (feports2.go).
	vers atomic.Pointer[[]string]
	// ver: the last version answer (bulk105.go: 10.5 bulk reads and FPIN).
	ver atomic.Pointer[Version]
	// bulkInfo: array -> which performance path the last cycle used (probe, Sources).
	bulkInfo sync.Map
}

// New builds a client. transport is nil outside tests.
func New(src config.Source, transport http.RoundTripper) (*Client, error) {
	pw, err := src.Password()
	if err != nil {
		return nil, err
	}
	c := &Client{src: src, pw: pw}
	c.http, err = httpx.New(httpx.Options{
		BaseURL:            src.URL,
		CAFile:             src.CAFile,
		TLSServerName:      src.TLSServerName,
		InsecureSkipVerify: src.InsecureSkipVerify,
		LegacyTLS:          src.TLSLegacy,
		Budget:             sched.NewBudget(src.Budget.MaxSessions, src.Budget.MaxCallsPerSecond),
		Source:             src.Type, Instance: src.Name,
		Retries: src.Budget.RetryCount(),
		// Read per request: a rotated Secret is used at once, not after
		// many refusals with the old password (which can lock the account).
		Auth:      func(r *http.Request) { r.SetBasicAuth(src.Username, c.password()) },
		Transport: transport,
		// The one POST: the per-device metrics query, a read (see device.go).
		PostAllowlist: append([]string{pathVolumeMetrics}, classicPerfPaths()...),
		// A slow array's performance database answers after minutes: the
		// default 30 s header wait cut it before the per-call time (slowperf.go)
		// did. A timed-out call is not sent again; the collector asks less.
		ResponseHeaderTimeout: src.Deadline(),
		NoTimeoutRetry:        true,
		// Basic auth goes with every call: a wrong password would be one
		// failed sign-in per call (~100 a cycle over 24 arrays), enough to
		// lock the account. A 401 is checked once against the version call;
		// refused there too, the client stops sending (httpx.AuthPause).
		AuthProbe: "/univmax/restapi/version",
	})
	return c, err
}

// Version is what /univmax/restapi/version reports.
type Version struct {
	Version    string `json:"version"`     // e.g. T10.1.0.468
	APIVersion string `json:"api_version"` // e.g. 101
	// Supported is supported_api_versions (["101","100","92"]); the REST
	// versions this server answers under.
	Supported []string `json:"-"`
}

// UnmarshalJSON reads api_version and supported_api_versions as text or as
// numbers (101 or "101"): a number must not fail the whole sign-in check.
func (v *Version) UnmarshalJSON(b []byte) error {
	var x struct {
		Version    json.RawMessage   `json:"version"`
		APIVersion json.RawMessage   `json:"api_version"`
		Supported  []json.RawMessage `json:"supported_api_versions"`
	}
	if err := json.Unmarshal(b, &x); err != nil {
		return err
	}
	v.Version, v.APIVersion, v.Supported = flexID(x.Version), flexID(x.APIVersion), nil
	for _, r := range x.Supported {
		if s := flexID(r); s != "" {
			v.Supported = append(v.Supported, s)
		}
	}
	return nil
}

var verRe = regexp.MustCompile(`(\d+)\.(\d+)`)

// Enhanced reports whether this Unisphere has the enhanced API (10.1 or later).
func (v Version) Enhanced() bool {
	m := verRe.FindStringSubmatch(v.Version)
	if m == nil {
		return false
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	return major > 10 || (major == 10 && minor >= 1)
}

// GetVersion reads the server version.
func (c *Client) GetVersion(ctx context.Context) (Version, error) {
	var v Version
	err := c.http.GetJSON(ctx, "/univmax/restapi/version", &v)
	if err == nil {
		c.setVersions(v)
		c.ver.Store(&v)
	}
	return v, err
}

// Arrays returns the configured arrays, or every array the server knows.
func (c *Client) Arrays(ctx context.Context, apiVersion string) ([]string, error) {
	if len(c.src.Unisphere.Arrays) > 0 {
		return c.configuredArrays(), nil
	}
	var out struct {
		SymmetrixID []json.RawMessage `json:"symmetrixId"`
	}
	err := c.http.GetJSON(ctx, "/univmax/restapi/"+apiVersion+"/sloprovisioning/symmetrix", &out)
	return arrayIDs(out.SymmetrixID), err
}

// configuredArrays are the arrays named in the config, in the same form the
// server's own list gives them: trimmed, a serial written without its leading
// zeros ("197900123") given back its 12 digits, so a hand-typed list keys
// every metric and topology row the way the other sources do.
func (c *Client) configuredArrays() []string {
	out := make([]string, 0, len(c.src.Unisphere.Arrays))
	for _, a := range c.src.Unisphere.Arrays {
		if a = strings.TrimSpace(a); a == "" {
			continue
		}
		if len(a) < 12 && strings.Trim(a, "0123456789") == "" {
			a = strings.Repeat("0", 12-len(a)) + a
		}
		out = append(out, a)
	}
	return out
}

// arrayIDs reads the array list: "000197900049", or a number (197900049,
// leading zeros lost) given back its 12 digits. Anything else is left out.
func arrayIDs(raw []json.RawMessage) []string {
	ids := make([]string, 0, len(raw))
	for _, r := range raw {
		var s string
		if json.Unmarshal(r, &s) == nil {
			if s = strings.TrimSpace(s); s != "" {
				// A serial printed without its leading zeros ("197900123")
				// is the array of "000197900123": one key for every source.
				if len(s) < 12 && strings.Trim(s, "0123456789") == "" {
					s = strings.Repeat("0", 12-len(s)) + s
				}
				ids = append(ids, s)
			}
			continue
		}
		var n json.Number
		if json.Unmarshal(r, &n) == nil {
			if i, err := n.Int64(); err == nil && i > 0 {
				s := strconv.FormatInt(i, 10)
				if len(s) < 12 {
					s = strings.Repeat("0", 12-len(s)) + s
				}
				ids = append(ids, s)
			}
		}
	}
	return ids
}

// CountObjects lists one enhanced-API object type (volumes, storage-groups,
// masking-views, ports ...) selecting only the given fields, and returns how
// many came back. Step 2 replaces the count with a streaming parser into the topology.
func (c *Client) CountObjects(ctx context.Context, array, object string, fields []string) (int, error) {
	q := url.Values{"select": {strings.Join(fields, ",")}}
	var raw json.RawMessage
	if err := c.getList(ctx, "/univmax/rest/v1/systems/"+url.PathEscape(array)+"/"+object+"?"+q.Encode(), &raw); err != nil {
		return 0, err
	}
	return countItems(raw)
}

// countItems accepts either a bare JSON array or an object with one array
// field (the list key differs per object type and Unisphere release).
func countItems(raw json.RawMessage) (int, error) {
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err == nil {
		return len(list), nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return 0, fmt.Errorf("unexpected list shape: %w", err)
	}
	for _, v := range obj {
		if err := json.Unmarshal(v, &list); err == nil {
			return len(list), nil
		}
	}
	return 0, fmt.Errorf("no list in response (keys: %s)", keys(obj))
}

func keys(m map[string]json.RawMessage) string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	return strings.Join(ks, ",")
}

// CategoryMetrics is the enhanced performance-categories answer.
type CategoryMetrics struct {
	ID              string           `json:"id"`
	MetricInstances []metricInstance `json:"metric_instances"`
	// Message is the text of an answer that carries one instead of
	// numbers (Unisphere answers 200 {"message": "..."} for an array whose
	// performance data is not ready); "" otherwise.
	Message string `json:"message,omitempty"`
	// keep, when set, drops every row field it rejects while the answer
	// is decoded (catdecode.go); nil keeps every field.
	keep func(string) bool
}

type metricInstance struct {
	ID      string                       `json:"id"`
	Metrics []map[string]json.RawMessage `json:"metrics"`
}

// Instances is how many components (storage groups, ports ...) reported.
func (m CategoryMetrics) Instances() int { return len(m.MetricInstances) }

// Newest returns the latest interval timestamp in the answer: this is the
// SOURCE time each sample is stored under (no-gap rule 2).
func (m CategoryMetrics) Newest() (time.Time, bool) {
	var newest time.Time
	for _, inst := range m.MetricInstances {
		for _, row := range inst.Metrics {
			if ts, ok := rowTime(row); ok && ts.After(newest) {
				newest = ts
			}
		}
	}
	return newest, !newest.IsZero()
}

// Category reads the latest 5-minute (diagnostic) values for one category.
func (c *Client) Category(ctx context.Context, array, category string) (CategoryMetrics, error) {
	return c.category(ctx, array, category, nil)
}

// category asks for every metric of the category (metric_type=All): by
// default the enhanced API returns KPI metrics only, and StorageGroup
// AllocatedCapacity and RDFA TimeSinceLastSwitch / DurationOfLastCycle are
// not KPIs. A server that answers 400 to the parameter is asked without it,
// from then on (parsers treat absent metrics as absent).
func (c *Client) category(ctx context.Context, array, category string, filters []string) (CategoryMetrics, error) {
	return c.categoryKeep(ctx, array, category, filters, nil)
}

// categoryKeep is category, keeping only the row fields keep accepts (nil: all).
func (c *Client) categoryKeep(ctx context.Context, array, category string, filters []string, keep func(string) bool) (CategoryMetrics, error) {
	return c.categoryAsk(ctx, array, category, filters, keep, false)
}

// categoryAsk is categoryKeep; kpi asks the KPI metrics only (no
// metric_type=All) for this call: a far smaller answer (perf3.go).
func (c *Client) categoryAsk(ctx context.Context, array, category string, filters []string, keep func(string) bool, kpi bool) (CategoryMetrics, error) {
	m, err := c.categoryAsk1(ctx, array, category, filters, keep, kpi)
	normArrayIDs(category, &m)
	return m, err
}

func (c *Client) categoryAsk1(ctx context.Context, array, category string, filters []string, keep func(string) bool, kpi bool) (CategoryMetrics, error) {
	path := "/univmax/rest/v1/systems/" + url.PathEscape(array) + "/performance-categories/" + url.PathEscape(category)
	q := url.Values{}
	if len(filters) > 0 {
		q.Set("filter", strings.Join(filters, ","))
	}
	ask := func(all bool) (CategoryMetrics, error) {
		m := CategoryMetrics{keep: keep}
		v := q
		if all {
			v = url.Values{"metric_type": {"All"}}
			for k, x := range q {
				v[k] = x
			}
		}
		p := path
		if len(v) > 0 {
			p += "?" + v.Encode()
		}
		err := c.http.GetJSON(ctx, p, &m)
		if err == nil {
			c.perfEnhOK.Store(true)
		}
		return m, err
	}
	// A Unisphere without the enhanced performance API (9.2, 10.0) is read
	// through the classic one for an hour (perfclassic.go).
	pkey := c.src.Name + "|" + array + "|perf-enhanced-missing"
	if c.learn.has(pkey) {
		m, err := c.categoryClassic(ctx, array, category, filters, keep, kpi)
		if errors.Is(err, errNoClassicPerf) {
			sources.Problem(config.TypeUnisphere, c.src.Name, "perf_category_not_here",
				"array "+array+": performance category "+category+" is only in the enhanced API, which this Unisphere does not have: not read")
			return CategoryMetrics{keep: keep}, nil
		}
		return m, err
	}
	if kpi || c.kpiOnly.Load() {
		m, err := ask(false)
		return c.classicIfMissing(ctx, pkey, array, category, filters, keep, kpi, m, err)
	}
	m, err := ask(true)
	if isMissingPath(err) {
		return c.classicIfMissing(ctx, pkey, array, category, filters, keep, kpi, m, err)
	}
	var se *httpx.StatusError
	if errors.As(err, &se) && se.Code == http.StatusBadRequest {
		if m2, err2 := ask(false); err2 == nil {
			c.kpiOnly.Store(true)
			return m2, nil
		}
	}
	return m, err
}

// classicIfMissing: err says the enhanced performance path is not on this
// version: learn it and read the classic way; else err is returned as it is.
func (c *Client) classicIfMissing(ctx context.Context, pkey, array, category string, filters []string, keep func(string) bool, kpi bool, m CategoryMetrics, err error) (CategoryMetrics, error) {
	if err == nil || !isMissingPath(err) || c.perfEnhOK.Load() {
		return m, err
	}
	m2, cerr := c.categoryClassic(ctx, array, category, filters, keep, kpi)
	if errors.Is(cerr, errNoClassicPerf) {
		return m, err // RDFA, RDFS: no classic reading; the original answer
	}
	if cerr != nil {
		return m, err // classic did not answer either: the enhanced error says what is missing
	}
	c.learn.set(pkey, nil)
	sources.Problem(config.TypeUnisphere, c.src.Name, "perf_enhanced_missing",
		"array "+array+": this Unisphere has no enhanced performance API ("+err.Error()+"); numbers are read through the classic API, asked again in an hour")
	return m2, cerr
}

// Probe runs one read-only cycle: version, arrays, then per array the
// hourly inventory lists (ids only) and the 5-minute performance categories.
func (c *Client) Probe(ctx context.Context, now time.Time) *probe.Report {
	rec := probe.NewRecorder(config.TypeUnisphere, c.src.Name, c.src.Deadline(), func() (int64, int64) {
		s := c.http.Stats()
		return s.Calls, s.Bytes
	})
	ctx, cancel := context.WithTimeout(ctx, c.src.Deadline())
	defer cancel()

	var ver Version
	if err := rec.Step("version", func() (n int, err error) { ver, err = c.GetVersion(ctx); return 0, err }); err != nil {
		return rec.Finish(err)
	}
	rec.R.Version = ver.Version
	if !ver.Enhanced() {
		rec.R.Note("enhanced API", "not announced by version "+ver.Version+": each read falls back to the classic API when its enhanced path is missing")
	}

	var arrays []string
	api := ver.APIVer()
	if err := rec.Step("arrays", func() (n int, err error) { arrays, api, err = c.ArraysAny(ctx, ver); return len(arrays), err }); err != nil {
		return rec.Finish(err)
	}
	rec.R.Note("arrays", strconv.Itoa(len(arrays)))
	// As the collector: arrays this Unisphere sees only remotely (SRDF
	// partners) are read from the Unisphere where they are local.
	if len(c.src.Unisphere.Arrays) == 0 {
		local := (&Collector{c: c}).localOnly(ctx, api, arrays)
		var remote []string
		for _, a := range arrays {
			if !slices.Contains(local, a) {
				remote = append(remote, a)
			}
		}
		if len(remote) > 0 {
			rec.R.Note("remote arrays skipped", strings.Join(remote, " "))
		}
		arrays = local
	}
	rec.R.Note("local arrays", strings.Join(arrays, " "))

	var firstErr error
	keep := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	var newest time.Time
	for i, a := range arrays {
		if i == 0 {
			c.probeFields(ctx, rec, ver.APIVersion, a)
		}
		c.probe105(ctx, rec, ver, a) // which performance path, FPIN (bulk105.go)
		for _, obj := range []string{"volumes", "storage-groups"} {
			keep(rec.Step(a+" "+obj+" (ids)", func() (int, error) {
				n, err := c.CountObjects(ctx, a, obj, []string{"id"})
				rec.R.Objects += n
				return n, err
			}))
		}
		keep(rec.Step(a+" ports (with WWPN)", func() (int, error) {
			ps, info, err := c.FEPorts(ctx, ver.APIVersion, a)
			rec.R.Note(a+" front-end ports", "array "+a+": "+info)
			if len(ps) > 0 {
				rec.R.Note(a+" port", ps[0].ID+" "+ps[0].WWPN)
			}
			return len(ps), err
		}))
		// Replication is best effort in the collector too: noted, never failing the probe.
		var rep Replication
		rec.Step(a+" replication (SRDF, snapshots)", func() (int, error) {
			var err error
			rep, err = c.Replication(ctx, ver.APIVersion, a, Replication{}, MaxRepSGs)
			if err != nil {
				rec.R.Note(a+" srdf unread", "array "+a+": SRDF and SnapVX not read ("+err.Error()+"): its devices show replication not checked on the LUN page and are never safe on Reclaim")
			}
			rec.R.Note(a+" srdf", fmt.Sprintf("%d groups, %d sg pairs, %d sgs with snapshots, async %v", len(rep.Groups), len(rep.SRDF), len(rep.Snaps), rep.HasAsync()))
			if len(rep.SRDF) > 0 {
				s := rep.SRDF[0]
				rec.R.Note(a+" srdf sample", fmt.Sprintf("%s rdfg %d %s %s %v", s.SG, s.Group, s.Mode, s.Type, s.States))
			}
			return len(rep.Groups) + len(rep.SRDF), err
		})
		if rep.HasAsync() && !slices.Contains(c.src.Unisphere.Categories, "RDFA") {
			rec.Step(a+" perf RDFA (SRDF/A lag)", func() (int, error) {
				m, err := c.Category(ctx, a, "RDFA")
				return m.Instances(), err
			})
		}
		// Write pending and SRDF/S write time: best effort, as in the collector.
		if !slices.Contains(c.src.Unisphere.Categories, "Array") {
			rec.Step(a+" perf Array (write pending)", func() (int, error) {
				m, err := c.Category(ctx, a, "Array")
				deepFieldCheck(rec, a, "Array", m)
				return m.Instances(), err
			})
		}
		if rep.HasSync() && !slices.Contains(c.src.Unisphere.Categories, "RDFS") {
			rec.Step(a+" perf RDFS (SRDF/S write time)", func() (int, error) {
				m, err := c.Category(ctx, a, "RDFS")
				return m.Instances(), err
			})
		}
		c.probeDeep(rec, func(cat string) (CategoryMetrics, error) { return c.Category(ctx, a, cat) }, a, rep.HasSync())
		noNumbers := false // a category refused or empty: the registration is asked (perf3.go)
		for _, cat := range c.src.Unisphere.Categories {
			keepPerf := func(err error) {
				// One array refusing its numbers (not registered for
				// performance, no role on it) is that array's problem: the
				// collector goes on with the others, so the probe does too.
				var se *httpx.StatusError
				if errors.As(err, &se) && se.Code >= 400 && se.Code < 500 && se.Code != http.StatusTooManyRequests {
					noNumbers = true
					rec.R.Check(probe.Warn, a+" perf "+cat+" refused", fmt.Sprintf("array %s: Unisphere refused %s numbers (HTTP %d): array not registered for performance, or the account has no role on it? The other arrays are read", a, cat, se.Code))
					return
				}
				keep(err)
			}
			keepPerf(rec.Step(a+" perf "+cat, func() (int, error) {
				t0 := time.Now()
				m, err := c.Category(ctx, a, cat)
				deepFieldCheck(rec, a, cat, m)
				if line := slowNote(a, cat, time.Since(t0), c.src.Deadline()); line != "" {
					rec.R.Check(probe.Warn, a+" perf "+cat+" time", line)
				}
				if ts, ok := m.Newest(); ok && ts.After(newest) {
					newest = ts
				}
				if b := scanBad(cat, m); b.Values+b.Rows > 0 {
					rec.R.Check(probe.Warn, a+" perf "+cat+" values", b.String())
				}
				if err == nil && m.Instances() == 0 {
					noNumbers = true
				}
				if m.Instances() == 0 && m.Message != "" {
					rec.R.Check(probe.Warn, a+" perf "+cat+" message", fmt.Sprintf("array %s: Unisphere answered %s with no numbers: %q (the collector does not re-fetch each group; asked again next cycle)", a, cat, clipText(m.Message, 160)))
				}
				return m.Instances(), err
			}))
		}
		// Registration for performance: an unregistered array has no numbers,
		// and its answers alone do not say why (perf3.go). Best effort, asked
		// only when a category was refused or empty.
		if noNumbers {
			rec.Step(a+" perf registration", func() (int, error) {
				reg, known, err := c.PerfRegistration(ctx, a)
				switch {
				case err != nil || !known:
					rec.R.Note(a+" perf registration", "Unisphere did not say whether the array is registered for performance")
				case reg:
					rec.R.Note(a+" perf registration", "registered for diagnostic (5-minute) data")
				default:
					rec.R.Check(probe.Warn, a+" perf registration", notRegisteredLine(a))
				}
				return 0, nil
			})
		}
	}
	if !newest.IsZero() {
		rec.R.Note("lag", now.Sub(newest).Round(time.Second).String())
	}
	return rec.Finish(firstErr)
}

// probeFields reads, on one array, the hourly calls the collector makes
// beyond the counts above, so the field check sees their keys: volumes with
// the inventory fields, effective_used_capacity_gb (reclaim) and SRP
// capacity. Best effort: noted, never failing the probe.
func (c *Client) probeFields(ctx context.Context, rec *probe.Recorder, apiVersion, a string) {
	var vols []Volume
	rec.Step(a+" volumes (inventory fields)", func() (int, error) {
		vs, err := c.Volumes(ctx, a)
		vols = vs
		borrowed, multiSG := 0, 0
		for _, v := range vs {
			if v.Borrowed {
				borrowed++
			}
			if len(v.SGs) > 1 {
				multiSG++
			}
		}
		if len(vs) > 0 {
			rec.R.Note(a+" volumes", fmt.Sprintf("%d, %d with effective_wwn not their wwn (SRDF/Metro R2 or migration), %d in more than one storage group", len(vs), borrowed, multiSG))
			rec.R.Note(a+" volume NAA", c.VolumeInfo()+" (sample "+vs[0].ID+" "+vs[0].NAA+")")
			noNAA, derived := countFrom(vs, ""), countFrom(vs, "derived")
			switch {
			case noNAA > 0:
				rec.R.Check(probe.Warn, a+" volumes without NAA", fmt.Sprintf("%d of %d: no WWN attribute and the device id did not fit; %s", noNAA, len(vs), c.VolumeInfo()))
			case derived > 0:
				rec.R.Check(probe.Warn, a+" volume NAA derived", fmt.Sprintf("%d of %d had no WWN attribute; NAA built from array serial + device id (SRDF/Metro R2 and migration targets may differ); %s", derived, len(vs), c.VolumeInfo()))
			default:
				rec.R.Check(probe.OK, a+" volume NAA", c.VolumeInfo())
			}
			if p := c.volBad.Load(); p != nil && *p != "" {
				rec.R.Check(probe.Warn, a+" volume values", *p)
			}
		}
		return len(vs), err
	})
	// Per-device numbers (unisphere.device_metrics): one ranged call over the
	// first 50 devices in a storage group, to see that each row names its
	// device. Turn device_metrics on only when this is OK.
	if ch := deviceChunks(vols, 50); len(ch) > 0 {
		first := ch[0]
		rec.Step(a+" devices ranged (per-device numbers)", func() (int, error) {
			end := time.Now()
			rows, err := c.DeviceRangeMetrics(ctx, a, first[0].ID, first[len(first)-1].ID, end.Add(-15*time.Minute), end)
			_, _, miss := deviceSamples(c.src.Name, a, first, rows, time.Time{})
			switch {
			case errors.Is(err, ErrNoDeviceID):
				rec.R.Check(probe.Warn, a+" per-device numbers", "the ranged answer does not name each row's device: keep unisphere.device_metrics off")
			case err != nil:
				rec.R.Check(probe.Warn, a+" per-device numbers", err.Error())
			default:
				rec.R.Check(probe.OK, a+" per-device numbers", fmt.Sprintf("%d rows for devices %s-%s, %d of %d devices answered nothing (device_metrics %v)",
					len(rows), first[0].ID, first[len(first)-1].ID, miss, len(first), c.src.Unisphere.DeviceMetrics))
			}
			return len(rows), err
		})
	}
	rec.Step(a+" volumes (effective_used_capacity_gb, field check)", func() (int, error) {
		return c.CountObjects(ctx, a, "volumes", []string{"id", "effective_used_capacity_gb"})
	})
	rec.Step(a+" masking views, port groups, hosts", func() (int, error) {
		m, err := c.Masking(ctx, apiVersion, a, maskCache{})
		rec.R.Note(a+" masking", fmt.Sprintf("%d views, %d port groups, %d initiator groups, classic %v", len(m.Views), len(m.PortGroups), len(m.Initiators), c.classicMasking.Load()))
		if len(m.Views) > 0 {
			v := m.Views[0]
			rec.R.Note(a+" masking sample", fmt.Sprintf("view %s sg %s pg %s ig %s", v.ID, v.SG, v.PG, v.IG))
		}
		return len(m.Views), err
	})
	rec.Step(a+" srp capacity", func() (int, error) {
		s, err := c.SRPs(ctx, apiVersion, a)
		return len(s), err
	})
}

// password reads the source's password now (a rotated Secret is used at
// once); while the file cannot be read, the last one read is used.
func (c *Client) password() string {
	if pw, err := c.src.Password(); err == nil {
		return pw
	}
	return c.pw
}
