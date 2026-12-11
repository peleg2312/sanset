package config

// PortMonitor tunes the MDS port-monitor policy audit (docs/port-monitor.md).
// The audit compares every switch's active port-monitor policies with a
// reference: Cisco's sample EdgePorts and CorePorts policies, built in
// (internal/sources/mds/portmonitor_ref.go). An entry here replaces the
// built-in value of one counter for one port type.
type PortMonitor struct {
	// Reference: per port type and counter, the values to compare against.
	Reference []PortMonitorRef `yaml:"reference" json:"reference"`
	// SlowportMs: the slowport-monitor admin delay expected on core and edge
	// ports, ms. 0 = Cisco's 1 ms.
	SlowportMs int `yaml:"slowport_ms" json:"slowport_ms"`
}

// PortMonitorRef is one counter of the reference policy for one port type.
type PortMonitorRef struct {
	Type    string `yaml:"type" json:"type"`       // edge | core
	Counter string `yaml:"counter" json:"counter"` // e.g. txwait, credit-loss-reco
	Poll    int    `yaml:"poll" json:"poll"`       // poll interval, seconds
	Mode    string `yaml:"mode" json:"mode"`       // delta | absolute
	Rising  int64  `yaml:"rising" json:"rising"`   // rising threshold
	Falling int64  `yaml:"falling" json:"falling"` // falling threshold
	Event   int    `yaml:"event" json:"event"`     // event level, both thresholds
	// Off: the reference does not monitor this counter (no monitor counter).
	Off bool `yaml:"off" json:"off"`
}
