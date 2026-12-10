// Command sansim serves a synthetic estate at the site's full scale through
// fake versions of every source API, writes the kuparashit exports, and
// writes a SANset config that points at the fakes. Development only.
//
//	sansim -dir /tmp/sansim [-scale full|2x|small] [-day normal|bad] [-port 19000] [-fault kup-partial,empty-list,...] [-kup-shape a|b|c] [-kup-folder]
//	SIM_PW=x sanset collector -config /tmp/sansim/config.yaml
//	sansim backfill [-vm URL]   # 28 days of normal history (backfill.go)
//	sansim metrics-save|metrics-load  # keep and restore a warmed run's metrics (snapshot.go, scripts/fullscale.sh)
package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"flag"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/events"
	"github.com/peleg2312/sanset/internal/sim"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "load" {
		runLoad(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "backfill" {
		runBackfill(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "metrics-save" {
		runMetricsSave(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "metrics-load" {
		runMetricsLoad(os.Args[2:])
		return
	}
	dir := flag.String("dir", "/tmp/sansim", "output folder")
	scale := flag.String("scale", "full", "full, 2x (twice the site) or small")
	port := flag.Int("port", 19000, "first port")
	vm := flag.String("vm", "http://127.0.0.1:8428", "VictoriaMetrics URL")
	day := flag.String("day", "normal", "normal or bad (docs/simulation.md: bad day)")
	push := flag.Duration("harvest-push", time.Minute, "copy the fake Harvest exporters into VictoriaMetrics this often (0: off)")
	mdsRel := flag.String("mds-releases", "", "MDS switches answer like the NX-OS releases differ: mixed (9.4, 8.4, 9.2, 8.2 in turn) or 8.2, 8.4, 9.2, 9.4 for all (docs/simulation.md)")
	mdsSlow := flag.String("mds-slow", "", "some or all MDS switches answer joined NX-API calls slowly (3 s): with a short -answer wait the collector must split calls")
	harvestVer := flag.String("harvest-version", "", "fake Harvest exporters serve this Harvest release's metric and label shapes, e.g. 24.05 (no serial_hex, no lun_total_ops) or 22.08; empty: 26.11 (docs/vendor/harvest.md)")
	pfGen2 := flag.String("pflex-gen2", "", "PowerFlex systems that answer like 5.x (Gen2, /dtapi metrics): some (one in three) or all")
	pfNoBulk := flag.Bool("pflex-no-bulk", false, "PowerFlex gateways answer 404 to the bulk statistics query (per-type form only)")
	kupShape := flag.String("kup-shape", "a", "shape of the fake kuparashit API's downloads: a (by vCenter), b (rows), c (by name); docs/kuparashit.md")
	devMetrics := flag.Bool("device-metrics", true, "turn on the PowerMax per-device pull (unisphere.device_metrics) in the written config (docs/per-lun.md)")
	kupFolder := flag.Bool("kup-folder", false, "point the config at the kuparashit export folder instead of the fake kuparashit API")
	meterAddr := flag.String("meter", "127.0.0.1:19099", "serve per-source request counts at this address (/load, /load?paths=1, POST /load/reset); empty: off")
	apiListen := flag.String("api-listen", "127.0.0.1:18100", "the api's listen address in the written config")
	colListen := flag.String("collector-listen", "127.0.0.1:18080", "the collector's listen address in the written config")
	alerts := flag.String("alerts", "", "post Grafana webhook alerts here every 5 minutes on a bad day, e.g. http://127.0.0.1:18100/api/alerts/grafana (token in <dir>/grafana-webhook-token)")
	syslogTo := flag.String("syslog-to", "", "also send syslog lines (UDP, RFC 3164) to this address every minute, e.g. a VictoriaLogs listener 127.0.0.1:1514")
	ontapRest := flag.String("ontap-rest", "", "also serve an ONTAP REST fake per cluster and read it directly (type ontap-rest): all (direct only, Harvest not pushed), both (direct and Harvest for every cluster) or some (odd clusters direct, even ones Harvest); empty: off (docs/simulation.md)")
	ontapRestVer := flag.String("ontap-rest-version", "", "ONTAP version the REST fakes report: 9.8, 9.9 or 9.10 serve only the statistics fields (no counter tables); empty: 9.14")
	ontapPrefer := flag.String("ontap-prefer", "", "with -ontap-rest both: write prefer: harvest on the direct sources (default direct)")
	vcMode := flag.String("vcenters", "", "fake vCenters (vSphere SOAP /sdk, one per estate vCenter) from -vcenter-port on: direct (the config reads vCenters directly, no Aria or kuparashit), both (all three, the dedupe at work) or empty (none)")
	vcPort := flag.Int("vcenter-port", 0, "first port of the fake vCenters; 0 = right after the other fake sources")
	faults := flag.String("fault", "", "partial outages, comma list: "+strings.Join(sim.FaultModes, ", ")+" (docs/simulation.md)")
	flag.Parse()
	var s sim.Scale
	switch *scale {
	case "full":
		s = sim.Full
	case "2x":
		s = sim.Double
	case "small":
		s = sim.Small
	default:
		log.Fatalf("-scale %q: want full, 2x or small", *scale)
	}
	t0 := time.Now()
	e := sim.New(s, 1)
	if *day == "bad" {
		e.MakeBadDay()
	}
	e.PFNoBulk = *pfNoBulk
	e.PFGen2 = *pfGen2
	e.MDSReleases = *mdsRel
	e.HarvestVersion = *harvestVer
	e.ONTAPRestVersion = *ontapRestVer
	direct := func(i int) bool { // read this ONTAP cluster through its REST fake (-ontap-rest)
		switch *ontapRest {
		case "all", "both":
			return true
		case "some":
			return i%2 == 0
		case "":
			return false
		}
		log.Fatalf("-ontap-rest %q: want all, both or some", *ontapRest)
		return false
	}
	e.MDSSlow = *mdsSlow
	must(e.SetFaults(*faults))
	must(e.WriteExports(filepath.Join(*dir, "kuparashit")))
	if e.Fault(sim.FaultKupPartial) {
		f, err := sim.TruncateExport(filepath.Join(*dir, "kuparashit"))
		must(err)
		log.Printf("fault %s: %s cut in half", sim.FaultKupPartial, f)
	}
	if e.Fault(sim.FaultTopologySplitVC) {
		f, err := sim.SplitExport(filepath.Join(*dir, "kuparashit"))
		must(err)
		log.Printf("fault %s: half of the first vCenter's hosts moved to %s", sim.FaultTopologySplitVC, f)
	}
	if e.Fault(sim.FaultTopologyBrokenInventory) {
		inv := filepath.Join(*dir, "inventory")
		must(sim.WriteBrokenInventory(inv))
		log.Printf("fault %s: unreadable saved inventories in %s (point collector.inventory_dir there)", sim.FaultTopologyBrokenInventory, inv)
	}
	rdm := 0
	for _, v := range e.VMs {
		if len(v.RDMs) >= 20 {
			rdm++
		}
	}
	log.Printf("estate: %d hosts, %d VMs (%d with 20+ RDMs), %d PowerMax devices, built in %v", len(e.Hosts), len(e.VMs), rdm, len(e.Devices), time.Since(t0))

	var meter *sim.Meter
	if *meterAddr != "" {
		meter = sim.NewMeter()
		ln, err := net.Listen("tcp", *meterAddr)
		must(err)
		go http.Serve(ln, meter.Handler())
		log.Printf("request meter on http://%s/load", *meterAddr)
	}
	cert, caPEM := selfSigned(365)
	// UCS Central's certificate ends in 20 days: the Sources page and the
	// brief warn about it (docs/expiry.md). Both self-signed, both in ca.pem.
	ucsCert, ucsPEM := selfSigned(20)
	must(os.WriteFile(filepath.Join(*dir, "ca.pem"), append(caPEM, ucsPEM...), 0o644))
	ca := filepath.Join(*dir, "ca.pem")
	sim.SelfSignedCert = func(days int) tls.Certificate { c, _ := selfSigned(days); return c } // net-tls-ca
	go sim.WatchNetFaults(filepath.Join(*dir, "netfaults"))                                    // transport faults at run time
	var srcs []string
	p := *port
	serve := func(name, typ string, h http.Handler, extra string) {
		addr := fmt.Sprintf("127.0.0.1:%d", p)
		p++
		c := cert
		if typ == "ucs" {
			c = ucsCert
		}
		ln, err := tls.Listen("tcp", addr, &tls.Config{Certificates: []tls.Certificate{c}})
		must(err)
		ln = e.NetListener(name, ln, addr, &tls.Config{Certificates: []tls.Certificate{c}}) // transport faults (faults_net.go)
		go http.Serve(ln, meter.Wrap(name, e.Outage(name, h)))
		srcs = append(srcs, fmt.Sprintf("  - {name: %s, type: %s, url: \"https://%s\", username: sim, password_env: SIM_PW, ca_file: %s%s}", name, typ, addr, ca, extra))
	}
	for i := 0; i < s.Arias; i++ {
		serve(fmt.Sprintf("aria-%d", i+1), "aria", e.Aria(i), "")
	}
	for i := 0; i < s.Unispheres; i++ {
		extra := ""
		if *devMetrics {
			extra = ", unisphere: {device_metrics: true}"
		}
		serve(fmt.Sprintf("unisphere-%d", i+1), "unisphere", e.Unisphere(i), extra)
	}
	for i := 0; i < s.Switches; i++ {
		name, fab := e.SwitchName(i)
		serve(name, "mds", e.MDS(i), ", mds: {fabric: "+fab+"}")
	}
	serve("ucsc", "ucs", e.UCSCentral(), "")
	if e.Fault(sim.FaultUCSSameNames) { // a second Central with a domain named like the first one's ucs-01
		serve("ucsc2", "ucs", e.UCSCentral2(), "")
	}
	// kuparashit API: esx, vm and ds downloads for every vCenter, token sign-in.
	kupDir := filepath.Join(*dir, "kuparashit")
	if !*kupFolder {
		tokFile := filepath.Join(*dir, "kuparashit-token")
		must(os.WriteFile(tokFile, []byte("sim-kup-token\n"), 0o600))
		h, err := e.KuparashitAPI(*kupShape, "sim-kup-token")
		must(err)
		addr := fmt.Sprintf("127.0.0.1:%d", p)
		p++
		ln, err := tls.Listen("tcp", addr, &tls.Config{Certificates: []tls.Certificate{cert}})
		must(err)
		ln = e.NetListener("kuparashit", ln, addr, &tls.Config{Certificates: []tls.Certificate{cert}})
		go http.Serve(ln, meter.Wrap("kuparashit", e.Outage("kuparashit", h)))
		srcs = append(srcs, fmt.Sprintf("  - {name: kuparashit, type: kuparashit, url: \"https://%s\", token_file: %s, ca_file: %s, interval: 10m}", addr, tokFile, ca))
		kupDir = filepath.Join(*dir, "kuparashit-api") // the API source writes here; the folder export stays for sanset topology
		log.Printf("kuparashit API on https://%s (shape %s, token in %s)", addr, *kupShape, tokFile)
	}
	for i := 0; i < s.PowerFlex; i++ {
		serve(fmt.Sprintf("pflex-%02d", i+1), "powerflex", e.PowerFlex(i), "")
	}
	// VAST Data: each cluster answers like another VMS release (internal/sim/vast.go).
	for i := range e.VASTs {
		extra := ""
		if i%3 == 2 { // API token only: no username, the token in a file
			tok := filepath.Join(*dir, "vast-token")
			must(os.WriteFile(tok, []byte(sim.VASTToken+"\n"), 0o600))
			serve(sim.VASTName(i), "vast", e.VAST(i), "")
			srcs[len(srcs)-1] = strings.Replace(srcs[len(srcs)-1], "username: sim, password_env: SIM_PW", "token_file: "+tok, 1)
			continue
		}
		serve(sim.VASTName(i), "vast", e.VAST(i), extra)
	}
	for i := 0; i < s.OCPClusters; i++ {
		// Its Thanos querier answers on the same address (PVC fullness).
		serve(fmt.Sprintf("ocp-%d", i+1), "openshift", e.OpenShift(i), fmt.Sprintf(", openshift: {thanos_url: \"https://127.0.0.1:%d\"}", p))
	}
	// Harvest exporters (plain HTTP /metrics, one per ONTAP cluster). On site
	// vmagent scrapes them; here a stand-in copies them into VictoriaMetrics.
	var harvest []string
	for i := 0; i < s.ONTAPClusters; i++ {
		addr := fmt.Sprintf("127.0.0.1:%d", p)
		p++
		ln, err := net.Listen("tcp", addr)
		must(err)
		go http.Serve(ln, meter.Wrap(fmt.Sprintf("harvest-%02d", i+1), e.Harvest(i)))
		harvest = append(harvest, "http://"+addr+"/metrics")
	}
	pushed := harvest
	if *ontapRest == "all" || *ontapRest == "some" { // those clusters are read directly, not through Harvest
		pushed = nil
		for i, h := range harvest {
			if !direct(i) {
				pushed = append(pushed, h)
			}
		}
	}
	if e.Fault(sim.FaultHarvestGap) && len(harvest) > 0 {
		pushed = harvest[1:] // the first cluster's exporter still answers, but nothing reaches VictoriaMetrics
		log.Printf("fault %s: %s not pushed", sim.FaultHarvestGap, harvest[0])
	}
	if *push > 0 && len(pushed) > 0 {
		go scrape(pushed, *vm+"/api/v1/import/prometheus", *push)
	}
	// Syslog events: a fake VictoriaLogs query API (docs/events.md) over
	// eight days of sample lines with a planted QUEUE FULL host and a PMON trip.
	logsAddr := fmt.Sprintf("127.0.0.1:%d", p)
	p++
	{
		ln, err := net.Listen("tcp", logsAddr)
		must(err)
		go http.Serve(ln, meter.Wrap("victorialogs", &events.FakeLogsQL{Store: e.Syslog()}))
		log.Printf("fake VictoriaLogs query API on http://%s", logsAddr)
	}
	if e.VMFaultsOn() { // vm-* faults: SANset reads and writes VictoriaMetrics through a faulty proxy
		h, err := e.VMFaults(*vm)
		must(err)
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
		must(err)
		p++
		go http.Serve(ln, h)
		*vm = "http://" + ln.Addr().String()
		log.Printf("metrics database faults on: VictoriaMetrics behind %s", *vm)
	}
	if *syslogTo != "" {
		go func() { must(e.SendSyslog(context.Background(), *syslogTo, time.Minute)) }()
	}
	// The team brain: fake GitLab and MCP servers after the Harvest exporters.
	brainCfg, next := serveBrain(p, cert, meter, *dir, ca)
	p = next
	// ONTAP REST fakes (-ontap-rest): one per cluster, after the brain, read directly by type ontap-rest.
	nRest := 0
	for i := 0; i < s.ONTAPClusters; i++ {
		if direct(i) {
			extra := ""
			if *ontapPrefer == "harvest" {
				extra = ", ontap: {prefer: harvest}"
			}
			serve(fmt.Sprintf("ontap-%02d", i+1), "ontap-rest", e.ONTAPRest(i), extra)
			nRest++
		}
	}
	if nRest > 0 {
		log.Printf("%d ONTAP REST fakes (version %s) read directly", nRest, cmpOr(*ontapRestVer, "9.14"))
	}
	// field-drift: sample answers every 2 minutes, so the rename shows within minutes (docs/drift.md).
	driftEvery := ""
	if e.Fault(sim.FaultFieldDrift) {
		driftEvery = "\n  drift_every: 2m"
		log.Printf("fault %s: unisphere-1 FEPort answers rename PercentBusy after %v", sim.FaultFieldDrift, sim.FieldDriftAfter)
	}
	sitesCfg := simSites(e)
	switch *vcMode {
	case "":
	case "direct", "both":
		if *vcPort == 0 {
			*vcPort = p
		}
		p = *vcPort + len(e.VCenterNames())
		for i, vc := range e.VCenterNames() {
			addr := fmt.Sprintf("127.0.0.1:%d", *vcPort+i)
			ln, err := tls.Listen("tcp", addr, &tls.Config{Certificates: []tls.Certificate{cert}})
			must(err)
			name := "vcenter-" + vc
			go http.Serve(ln, meter.Wrap(name, e.Outage(name, e.VCenter(vc))))
			srcs = append(srcs, fmt.Sprintf("  - {name: %s, type: vcenter, url: \"https://%s\", username: sim, password_env: SIM_PW, ca_file: %s, vcenter: {name: %s}}", name, addr, ca, vc))
		}
		if *vcMode == "direct" { // the vCenters replace Aria and kuparashit
			kept := srcs[:0]
			for _, l := range srcs {
				if !strings.Contains(l, "type: aria,") && !strings.Contains(l, "type: kuparashit,") {
					kept = append(kept, l)
				}
			}
			srcs = kept
			kupDir = filepath.Join(*dir, "kuparashit-unused")
		}
		log.Printf("%d fake vCenters on ports %d-%d (-vcenters %s)", len(e.VCenterNames()), *vcPort, *vcPort+len(e.VCenterNames())-1, *vcMode)
	default:
		log.Fatalf("-vcenters %q: want direct, both or empty", *vcMode)
	}
	cfg := fmt.Sprintf(`# Written by sansim. Points SANset at the simulated estate.
api: {listen: "%[6]s", collector_url: "http://%[7]s", snapshot_dir: %[1]s/api, vmauth_url: "%[2]s", events: {url: "http://%[8]s"},
  incidents: {webhook_token_file: %[1]s/grafana-webhook-token}}
collector:
  listen: "%[7]s"
  vmagent_url: "%[2]s/api/v1/import/prometheus"
  vmauth_url: "%[2]s"
  kuparashit_dir: %[4]s
  topology_path: %[1]s/topology.db
  inventory_dir: %[1]s/inventory%[9]s
# sansim copies the fake Harvest exporters into this VictoriaMetrics.
metrics: {harvest: {same_db: true}}
# The fake team brain (docs/simulation.md, Brain).
%[5]s
%[10]s
sources:
%[3]s
`, *dir, *vm, strings.Join(srcs, "\n"), kupDir, brainCfg, *apiListen, *colListen, logsAddr, driftEvery, sitesCfg)
	must(os.WriteFile(filepath.Join(*dir, "config.yaml"), []byte(cfg), 0o644))
	tok := filepath.Join(*dir, "grafana-webhook-token")
	must(os.WriteFile(tok, []byte("sansim\n"), 0o600))
	if *alerts != "" {
		go postAlerts(e, *alerts, "sansim")
	}
	log.Printf("%d fake sources, %d Harvest exporters and the brain (GitLab + 3 MCP servers) on ports %d-%d; config %s", len(srcs), len(harvest), *port, p-1, filepath.Join(*dir, "config.yaml"))
	select {}
}

// postAlerts is the site's Grafana stand-in: its webhook contact point
// posting the bad day's alerts to SANset every 5 minutes (local only).
func postAlerts(e *sim.Estate, url, token string) {
	c := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{Proxy: nil}}
	for {
		req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(e.GrafanaAlerts(time.Now())))
		if err == nil {
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", "application/json")
			if resp, err := c.Do(req); err != nil {
				log.Printf("alerts: %v", err)
			} else {
				resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					log.Printf("alerts: %s", resp.Status)
				}
			}
		}
		time.Sleep(5 * time.Minute)
	}
}

// scrape is a vmagent stand-in: it reads each exporter and posts the text
// to VictoriaMetrics' Prometheus import, every interval.
func scrape(targets []string, importURL string, every time.Duration) {
	c := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{Proxy: nil}}
	for {
		n := 0
		for _, t := range targets {
			resp, err := c.Get(t)
			if err != nil {
				continue
			}
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil {
				continue
			}
			if r, err := c.Post(importURL, "text/plain", bytes.NewReader(body)); err == nil {
				r.Body.Close()
				n += bytes.Count(body, []byte("\n"))
			}
		}
		log.Printf("harvest: %d samples into VictoriaMetrics", n)
		time.Sleep(every)
	}
}

func selfSigned(days int) (tls.Certificate, []byte) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(err)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "sansim"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Duration(days) * 24 * time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, DNSNames: []string{"localhost"},
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	must(err)
	kb, err := x509.MarshalECPrivateKey(key)
	must(err)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	c, err := tls.X509KeyPair(certPEM, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}))
	must(err)
	return c, certPEM
}

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

// simSites splits the estate into two data centers (docs/sites.md) along
// the way sansim lays it out: cluster c is in vCenter c%14+1 and on array
// c%24, so even clusters (odd vCenters, even arrays) are one site and odd
// ones the other. Switch k of each fabric carries arrays a%6 == k, so it
// goes with its arrays. Everything else (PowerFlex, OpenShift, UCS, ONTAP)
// gets its site from use.
func simSites(e *sim.Estate) string {
	var m [2][]string
	for v := 0; v < e.Scale.VCenters; v++ {
		m[v%2] = append(m[v%2], fmt.Sprintf("vc%02d", v+1))
	}
	for a := 0; a < e.Scale.Arrays; a++ {
		m[a%2] = append(m[a%2], sim.ArrayID(a))
	}
	for i := 0; i < e.Scale.Switches; i++ {
		name, _ := e.SwitchName(i)
		m[(i%(e.Scale.Switches/2))%2] = append(m[(i%(e.Scale.Switches/2))%2], name)
	}
	q := func(xs []string) string { return `"` + strings.Join(xs, `", "`) + `"` }
	return fmt.Sprintf("# Data centers (docs/sites.md).\nsites:\n  - {name: maof, match: [%s]}\n  - {name: fn, match: [%s]}", q(m[0]), q(m[1]))
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
