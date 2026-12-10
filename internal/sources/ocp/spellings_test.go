package ocp

import "testing"

// A PowerMax device id in a handle is read with or without its leading
// zeros and in any case: the same device, the same NAA.
func TestPowerMaxHandleDeviceSpellings(t *testing.T) {
	for _, dev := range []string{"00ABC", "0ABC", "ABC", "00abc", "0abc", "abc"} {
		pv := &PV{Driver: "csi-powermax.dellemc.com", Handle: "csi-k8s-pmax-1a2b3c4d5e-000120000001-" + dev}
		Resolve(pv, nil)
		if pv.NAA != PowerMaxNAA("000120000001", "00ABC") {
			t.Errorf("device %s: NAA %q", dev, pv.NAA)
		}
	}
	// Metro: both sides, short ids.
	pv := &PV{Driver: "csi-powermax.dellemc.com", Handle: "csi-k8s-pmax-1a2b3c4d5e-000120000001:000120000002-0abc:1f"}
	Resolve(pv, nil)
	if pv.NAA != PowerMaxNAA("000120000001", "00ABC") || pv.RemoteNAA != PowerMaxNAA("000120000002", "0001F") {
		t.Errorf("metro: %q %q", pv.NAA, pv.RemoteNAA)
	}
	// Under a driver name SANset does not know.
	pv = &PV{Driver: "csi.example.com", Handle: "csi-k8s-pmax-1a2b3c4d5e-000120000001-0abc"}
	Resolve(pv, nil)
	if pv.NAA != PowerMaxNAA("000120000001", "00ABC") {
		t.Errorf("unknown driver: %q", pv.NAA)
	}
}

// PowerFlex handles in upper case give the same ids.
func TestPowerFlexHandleUpperCase(t *testing.T) {
	pv := &PV{Driver: "csi-vxflexos.dellemc.com", Handle: "7B2F7C3A00000001-4A1B00000000000C"}
	Resolve(pv, nil)
	if pv.PFSystem != "7b2f7c3a00000001" || pv.PFVolume != "4a1b00000000000c" {
		t.Errorf("%+v", pv)
	}
}

// A short array serial in a handle is not padded: the NAA waits for the
// topology build, which knows the full serials (ResolveShort).
func TestPowerMaxShortSerialHandle(t *testing.T) {
	pv := &PV{Driver: "csi-powermax.dellemc.com", Handle: "csi-k8s-pmax-1a2b3c4d5e-0001-00ABC"}
	Resolve(pv, nil)
	if pv.NAA != "" || pv.PMArray != "0001" || pv.PMDev != "00ABC" || ShortSerial(pv.Handle) != "0001" {
		t.Fatalf("%+v", pv)
	}
	short, ok := ResolveShort(pv, func(s string) string {
		if s == "0001" {
			return "000120000001"
		}
		return ""
	})
	if !short || !ok || pv.NAA != PowerMaxNAA("000120000001", "00ABC") {
		t.Errorf("%v %v %+v", short, ok, pv)
	}
	// A full serial is read as before and needs no lookup.
	pv = &PV{Driver: "csi-powermax.dellemc.com", Handle: "csi-k8s-pmax-1a2b3c4d5e-000120000001-00ABC"}
	Resolve(pv, nil)
	if pv.PMArray != "" || pv.NAA == "" || ShortSerial(pv.Handle) != "" {
		t.Errorf("%+v", pv)
	}
}
