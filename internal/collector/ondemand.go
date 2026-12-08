package collector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// On-demand reads for the UI. They use the very client of the source's
// scheduled job, so they share its session and call budget (the per-source
// queue in CLAUDE.md). Identical requests are coalesced and answers are
// kept 30 seconds. Only the active collector has clients; a standby hands
// the request to the leader, like /topology.db.

const (
	ondemandTTL = 30 * time.Second
	// ondemandTimeout bounds one on-demand read: a person is waiting.
	ondemandTimeout = 15 * time.Second
	// ondemandDown: after a read fails because the source is down (5xx,
	// timeout, connection refused), further reads to it fail at once for this
	// long instead of each waiting out retries: on a bad day dozens of people
	// open device pages while a Unisphere is out.
	ondemandDown = 30 * time.Second
	// OndemandPerMinute caps live reads per source, whoever asks (all users,
	// all api replicas: they all come through the active collector). Cached
	// and coalesced answers do not count. Beyond it the UI is told to wait,
	// so a busy day of clicking never turns into a stream of calls.
	OndemandPerMinute = 30
	// ondemandBurst is how many may go at once before the per-minute pace applies.
	ondemandBurst = 10
	// ondemandMaxWait: a read past the allowance waits up to this long for
	// its turn (the person sees a slower answer) before it is refused.
	ondemandMaxWait = 8 * time.Second
)

// errBusy is a live read refused by the per-source cap.
type errBusy struct {
	source string
	wait   time.Duration
}

func (e *errBusy) Error() string {
	return fmt.Sprintf("too many live reads of %s right now (at most %d a minute); try again in %s", e.source, OndemandPerMinute, e.wait.Round(time.Second))
}

type ondemand struct {
	mu   sync.RWMutex
	mds  map[string]*mds.Client
	pmax map[string]*unisphere.Client

	cmu      sync.Mutex
	at       map[string]time.Time
	val      map[string]any
	inflight map[string]chan struct{}
	errs     map[string]error
	down     map[string]downMark // source -> until when reads fail fast
	bucket   map[string]*odBucket
}

// odBucket is a token bucket: ondemandBurst tokens, refilled at OndemandPerMinute.
type odBucket struct {
	tokens float64
	at     time.Time
}

// take books one read of source. It is free now (wait 0), or booked
// wait from now when that is at most ondemandMaxWait (the reader sleeps,
// then goes), or refused (ok false, wait = how long until one is free).
func (o *ondemand) take(source string, now time.Time) (wait time.Duration, ok bool) {
	if o.bucket == nil {
		o.bucket = map[string]*odBucket{}
	}
	b := o.bucket[source]
	if b == nil {
		b = &odBucket{tokens: ondemandBurst, at: now}
		o.bucket[source] = b
	}
	rate := float64(OndemandPerMinute) / 60 // tokens per second
	b.tokens = min(ondemandBurst, b.tokens+now.Sub(b.at).Seconds()*rate)
	b.at = now
	wait = time.Duration(max(0, 1-b.tokens) / rate * float64(time.Second))
	if wait > ondemandMaxWait {
		return wait - ondemandMaxWait, false
	}
	b.tokens-- // may go below 0: the readers queued behind it wait their turn
	return wait, true
}

type downMark struct {
	until time.Time
	err   error
}

// guard runs load for source unless the source failed in the last
// ondemandDown; a failure that means the source is down marks it.
func (o *ondemand) guard(source string, load func() (any, error)) func() (any, error) {
	return func() (any, error) {
		o.cmu.Lock()
		d, isDown := o.down[source]
		o.cmu.Unlock()
		if isDown && time.Now().Before(d.until) {
			return nil, fmt.Errorf("%s is not answering (retry in %s): %w", source, time.Until(d.until).Round(time.Second), d.err)
		}
		o.cmu.Lock()
		wait, ok := o.take(source, time.Now())
		o.cmu.Unlock()
		if !ok {
			metrics.Self.GetOrCreateCounter(fmt.Sprintf(`sanset_ondemand_refused_total{instance=%q}`, source)).Inc()
			return nil, &errBusy{source, wait}
		}
		if wait > 0 {
			time.Sleep(wait)
		}
		v, err := load()
		if err != nil && sourceDown(err) {
			o.cmu.Lock()
			if o.down == nil {
				o.down = map[string]downMark{}
			}
			o.down[source] = downMark{time.Now().Add(ondemandDown), err}
			o.cmu.Unlock()
		}
		return v, err
	}
}

// sourceDown: the error says the source itself is unavailable, not that
// this one request was wrong (a 4xx is about the request).
func sourceDown(err error) bool {
	var se *httpx.StatusError
	if errors.As(err, &se) {
		return se.Code >= 500
	}
	return true // timeout, connection refused, TLS
}

func (o *ondemand) setMDS(name string, c *mds.Client) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.mds == nil {
		o.mds = map[string]*mds.Client{}
	}
	o.mds[name] = c
}

// drop forgets a source's live-read client (source stopped or removed).
func (o *ondemand) drop(name string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.mds, name)
	delete(o.pmax, name)
}

func (o *ondemand) setPMax(name string, c *unisphere.Client) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.pmax == nil {
		o.pmax = map[string]*unisphere.Client{}
	}
	o.pmax[name] = c
}

// get coalesces identical keys and caches successes for ondemandTTL.
func (o *ondemand) get(key string, load func() (any, error)) (any, error) {
	o.cmu.Lock()
	if o.at == nil {
		o.at, o.val, o.inflight, o.errs = map[string]time.Time{}, map[string]any{}, map[string]chan struct{}{}, map[string]error{}
	}
	if v, ok := o.val[key]; ok && time.Since(o.at[key]) < ondemandTTL {
		o.cmu.Unlock()
		return v, nil
	}
	if ch, ok := o.inflight[key]; ok {
		o.cmu.Unlock()
		<-ch
		o.cmu.Lock()
		defer o.cmu.Unlock()
		if err := o.errs[key]; err != nil {
			return nil, err
		}
		return o.val[key], nil
	}
	ch := make(chan struct{})
	o.inflight[key] = ch
	o.cmu.Unlock()

	v, err := load()
	o.cmu.Lock()
	delete(o.inflight, key)
	for k, t := range o.at {
		if time.Since(t) >= ondemandTTL {
			delete(o.at, k)
			delete(o.val, k)
			delete(o.errs, k)
		}
	}
	if err == nil {
		o.val[key], o.at[key] = v, time.Now()
		delete(o.errs, key)
	} else {
		o.errs[key], o.at[key] = err, time.Now()
	}
	o.cmu.Unlock()
	close(ch)
	return v, err
}

// ITLRow is one LUN of an initiator-target flow, read live from the switch.
type ITLRow struct {
	Target, LUN           string
	ReadIOs, WriteIOs     float64
	ReadAvgMs, WriteAvgMs float64 // since the switch started counting the flow
	DALMs                 float64
	ReadMaxMs, WriteMaxMs float64
}

func (c *Collector) itl(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	c.od.mu.RLock()
	cl := c.od.mds[q.Get("source")]
	c.od.mu.RUnlock()
	if cl == nil {
		odErr(w, http.StatusNotFound, errors.New("no MDS source "+strconv.Quote(q.Get("source"))+" on this collector"))
		return
	}
	vsan, err := strconv.Atoi(q.Get("vsan"))
	side := q.Get("side")
	if err != nil || q.Get("port") == "" || q.Get("initiator") == "" || (side != "initiator" && side != "target") {
		odErr(w, http.StatusBadRequest, errors.New("source, side (initiator|target), port, vsan and initiator are required"))
		return
	}
	key := "itl|" + q.Get("source") + "|" + side + "|" + q.Get("port") + "|" + q.Get("vsan") + "|" + q.Get("initiator")
	v, err := c.od.get(key, c.od.guard(q.Get("source"), func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), ondemandTimeout)
		defer cancel()
		flows, err := cl.ReadITL(ctx, side, q.Get("port"), vsan, q.Get("initiator"))
		if err != nil {
			return nil, err
		}
		rows := make([]ITLRow, 0, len(flows))
		for _, f := range flows {
			rows = append(rows, ITLRow{Target: f.Target, LUN: f.LUN, ReadIOs: f.ReadIOs, WriteIOs: f.WriteIOs,
				ReadAvgMs: f.ReadLatencyMs(), WriteAvgMs: f.WriteLatencyMs(), DALMs: f.DALMs(), ReadMaxMs: f.ReadMaxUs / 1000, WriteMaxMs: f.WriteMaxUs / 1000})
		}
		return rows, nil
	}))
	odAnswer(w, v, err)
}

// DeviceSeries is one PowerMax device's last hour, read live from Unisphere.
type DeviceSeries struct {
	Array, Device string
	Points        []unisphere.DevicePoint
}

func (c *Collector) device(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	c.od.mu.RLock()
	cl := c.od.pmax[q.Get("source")]
	c.od.mu.RUnlock()
	if cl == nil {
		odErr(w, http.StatusNotFound, errors.New("no Unisphere source "+strconv.Quote(q.Get("source"))+" on this collector"))
		return
	}
	array, dev := q.Get("array"), q.Get("device")
	key := "dev|" + q.Get("source") + "|" + array + "|" + dev
	v, err := c.od.get(key, c.od.guard(q.Get("source"), func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), ondemandTimeout)
		defer cancel()
		pts, err := cl.DeviceLatency(ctx, array, dev, time.Now(), unisphere.MaxDeviceWindow)
		if err != nil {
			return nil, err
		}
		return DeviceSeries{Array: array, Device: dev, Points: pts}, nil
	}))
	odAnswer(w, v, err)
}

func odAnswer(w http.ResponseWriter, v any, err error) {
	var eb *errBusy
	if errors.As(err, &eb) {
		w.Header().Set("Retry-After", strconv.Itoa(int(eb.wait.Seconds())+1))
		odErr(w, http.StatusTooManyRequests, err)
		return
	}
	if err != nil {
		odErr(w, http.StatusBadGateway, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func odErr(w http.ResponseWriter, code int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"Error": err.Error()})
}
