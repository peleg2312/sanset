package unisphere

import (
	"errors"
	"fmt"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources"
)

// repFresh is how long a replication read vouches for an array's SRDF and
// SnapVX state: the hourly read, one missed hour, and some slack.
const repFresh = 150 * time.Minute

// repStatus is when an array's replication was last read whole, and whether
// a read was tried at all.
type repStatus struct {
	ok    time.Time
	tried bool
	// said: when the unread problem of this array was last raised; it is
	// raised once an hour, however often the read is tried (a probe, a retry).
	said time.Time
}

// noteRep records one array's hourly replication read. A failed read keeps
// the last state for repFresh; past that, and for an array never read, the
// array's devices are "replication not checked" on the LUN page and Reclaim
// (sanset_powermax_replication_read 0). Without it the API saw SRDF series
// from the other arrays and called the whole store read: a device in an
// SRDF pair whose array refused the read (403: a monitor role without
// replication rights, or no licence) showed "SRDF checked" with no hold.
func (col *Collector) noteRep(a string, err error, now time.Time) {
	if col.repSt == nil {
		col.repSt = map[string]repStatus{}
	}
	st := col.repSt[a]
	st.tried = true
	if err == nil {
		st.ok = now
	} else {
		what := fmt.Sprintf("array %s: SRDF and SnapVX state not read (%v)", a, err)
		if st.ok.IsZero() || now.Sub(st.ok) > repFresh {
			what += "; its devices show replication not checked on the LUN page and are never safe on Reclaim"
		} else {
			what += "; last good state kept, read again next hour"
		}
		if err != nil && is5xxErr(err) {
			what += " (Unisphere itself answered a server error on this array's replication data; SANset reads it again next hour)"
		}
		if st.said.IsZero() || now.Sub(st.said) >= time.Hour {
			sources.Problem(config.TypeUnisphere, col.c.src.Name, "replication_unread", what)
			st.said = now
		}
	}
	col.repSt[a] = st
}

// repReadSample is sanset_powermax_replication_read{array,instance}: 1 while
// the array's replication state is fresh, 0 when it is not (none before
// the first try).
func (col *Collector) repReadSample(a string, now time.Time) []metrics.Sample {
	st, ok := col.repSt[a]
	if !ok || !st.tried {
		return nil
	}
	v := 0.0
	if !st.ok.IsZero() && now.Sub(st.ok) <= repFresh {
		v = 1
	}
	return []metrics.Sample{metrics.NewSample("sanset_powermax_replication_read", v, now,
		metrics.L("array", a), metrics.L("instance", col.c.src.Name))}
}

func is5xxErr(err error) bool {
	var se *httpx.StatusError
	return errors.As(err, &se) && se.Code >= 500
}
