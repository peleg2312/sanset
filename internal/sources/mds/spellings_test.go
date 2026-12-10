package mds

import (
	"testing"
	"time"
)

// A switch that prints interfaces zero-padded ("fc01/01") or in upper case
// gives the same port label as every other series of that port ("fc1/1").
func TestPortLabelsOneSpelling(t *testing.T) {
	now := time.Now()
	for _, port := range []string{"fc1/1", "fc01/01", "FC1/1", " fc1/01 "} {
		for _, s := range FlowSamples("mds-a01", "A", []Flow{{Side: "initiator", Port: port, VSAN: 10, Initiator: "0x010030", Target: "0x01002a", ReadIOs: 1}}, now) {
			for _, l := range s.Labels {
				if l.Name == "port" && l.Value != "fc1/1" {
					t.Errorf("flow port %q gave label %q", port, l.Value)
				}
			}
		}
		for _, s := range OpticSamples("mds-a01", "A", map[string]*Optic{port: {RxDBm: -2}}, now) {
			for _, l := range s.Labels {
				if l.Name == "port" && l.Value != "fc1/1" {
					t.Errorf("optic port %q gave label %q", port, l.Value)
				}
			}
		}
	}
}
