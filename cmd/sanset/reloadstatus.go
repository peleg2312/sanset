package main

import "github.com/peleg2312/sanset/internal/metrics"

// reloadStatusMetric publishes sanset_config_reload_rejected: 1 while an edit
// of config.yaml or the Settings overlay is refused and the old config keeps
// running (the log line says why), 0 otherwise. Alert on it in Grafana.
func reloadStatusMetric(err error) {
	v := 0.0
	if err != nil {
		v = 1
	}
	metrics.Gauge("sanset_config_reload_rejected", v)
}
