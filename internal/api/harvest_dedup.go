package api

// naLUNKey are the labels that name one NetApp LUN in Harvest's series,
// whatever the template calls them (svm or vserver; lun and volume, or only
// path; qtree). Everything else on a series (instance, job, a Prometheus HA
// replica label, the exporter port) says who scraped it, not which LUN it is.
const naLUNKey = "cluster, svm, vserver, volume, qtree, lun, path"

// naVolKey names one NetApp volume in Harvest's volume_* series.
const naVolKey = "cluster, svm, vserver, volume"

// naPerLUN keeps one series per LUN before a sum. The same LUN reaches the
// database more than once when two scrapers read Harvest (a Prometheus HA
// pair writing to one VictoriaMetrics, or SANset's vmagent and the site's
// own), and for a while after every Harvest poller restart: the Prometheus
// exporter takes a port from port_range, so instance changes and the old
// series stays in every [15m] / [7d] window. sum by (cluster, svm, volume)
// then counted the LUN's IOPS two or more times (busier neighbours, a
// doubled 7-day normal). max by the LUN's own labels first counts it once.
func naPerLUN(expr string) string { return "max by (" + naLUNKey + ") (" + expr + ")" }

// naPerVol is naPerLUN for volume_* series.
func naPerVol(expr string) string { return "max by (" + naVolKey + ") (" + expr + ")" }
