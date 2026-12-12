package sim

import (
	"context"
	"fmt"
	"log"
	"net"
	"time"

	"github.com/peleg2312/sanset/internal/events"
)

// Syslog is the estate's syslog sample (events.SampleLines): the first host
// gets QUEUE FULL from its first LUN, the second a dead path, the first
// switch a port-monitor trip on fc1/12.
func (e *Estate) Syslog() *events.Sample {
	var se events.SampleEstate
	for i, h := range e.Hosts {
		if i == 12 {
			break
		}
		sh := events.SampleHost{Name: h.Name, HBAs: []string{"vmhba2", "vmhba3"}}
		if len(h.LUNs) > 0 {
			sh.Devices = h.LUNs[:min(len(h.LUNs), 3)]
		}
		se.Hosts = append(se.Hosts, sh)
	}
	for i := 0; i < e.Scale.Switches; i++ {
		n, _ := e.SwitchName(i)
		se.Switches = append(se.Switches, n)
	}
	for i := 1; i <= 8; i++ {
		se.Ports = append(se.Ports, fmt.Sprintf("fc1/%d", 10+i))
	}
	se.TripPort = "fc1/12"
	for i := 0; i < min(e.Scale.UCSDomains, 4); i++ {
		se.FIs = append(se.FIs, fmt.Sprintf("ucs-%02d", i+1))
	}
	se.PowerFlex = []string{"pflex-01"}
	se.Plants = e.esxLogSamplePlants() // ESXi log faults (faults_esxlog.go)
	return &events.Sample{E: se}
}

// SendSyslog sends the sample's lines of the last interval to addr (UDP,
// RFC 3164) every interval, as ESXi and MDS would to VictoriaLogs' listener.
func (e *Estate) SendSyslog(ctx context.Context, addr string, every time.Duration) error {
	c, err := net.Dial("udp", addr)
	if err != nil {
		return err
	}
	defer c.Close()
	st := e.Syslog()
	from := time.Now().Add(-every)
	for {
		to := time.Now()
		n := 0
		for _, l := range events.SampleLines(st.E, to, from, to) {
			if _, err := c.Write(events.RFC3164(l)); err == nil {
				n++
			}
		}
		log.Printf("syslog: %d lines to %s", n, addr)
		from = to
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(every):
		}
	}
}
