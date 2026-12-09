package mds

import (
	"math"
	"strings"
	"testing"
	"time"
)

func crlf(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }

func TestFLOGITextForms(t *testing.T) {
	const wide = `--------------------------------------------------------------------------------
INTERFACE        VSAN    FCID           PORT NAME               NODE NAME
--------------------------------------------------------------------------------
fc1/1            10    0x010000  20:00:00:25:b5:a0:00:01 20:00:00:25:b5:00:00:01
                           [a_very_long_device_alias_name_that_wraps]
san-port-channel 3  20  0x020000  50:00:09:73:00:00:00:01 50:00:09:73:00:00:00:00
vfc-port-channel 5  30  0x030000  20:00:00:25:b5:a0:00:09 20:00:00:25:b5:00:00:09
	fc2/40/1	10	0x010100	20:00:00:25:b5:a0:00:02	20:00:00:25:b5:00:00:02
fc1/1            10    0x010000  20:00:00:25:b5:a0:00:01 20:00:00:25:b5:00:00:01

Total number of flogi = 4.
`
	for name, in := range map[string]string{"lf": wide, "crlf": crlf(wide)} {
		got := ParseFLOGIText(in)
		if len(got) != 4 {
			t.Fatalf("%s: %d rows, want 4 (dup dropped): %+v", name, len(got), got)
		}
		ports := []string{}
		for _, l := range got {
			ports = append(ports, l.Port)
		}
		if strings.Join(ports, ",") != "fc1/1,fc2/40/1,san-port-channel3,vfc-port-channel5" {
			t.Errorf("%s ports %v", name, ports)
		}
		if n, ok := FLOGITotal(in); !ok || n != 4 {
			t.Errorf("%s total %d %v", name, n, ok)
		}
	}
	if _, ok := FLOGITotal("fc1/1 10 0x01"); ok {
		t.Error("no footer must say so")
	}
	if got := ParseFLOGIText("There are no flogi entries\n"); len(got) != 0 {
		t.Errorf("empty table: %v", got)
	}
}

func TestOpticsTextForms(t *testing.T) {
	const short = `fc1/1 sfp is present
    Temperature       : 31.70 C
    Voltage           : 3.31 V
    Optical Tx Power  : -4.22 dBm
    Optical Rx Power  : -40.00 dBm --
    Tx Fault count    : 0
fc1/2 sfp is present
  Temperature   35.00 C        75.00 C     -5.00 C     70.00 C        0.00 C
  Tx Power      0.50 mW        1.50 mW     0.10 mW     1.00 mW       0.20 mW
  Rx Power      N/A  3.00 dBm  -15.00 dBm    0.00 dBm    -11.00 dBm
fc1/3 sfp is present
  Rx Power      -2.00 dBm   -- 3.00 dBm  -15.00 dBm    0.00 dBm    -11.00 dBm
`
	for name, in := range map[string]string{"lf": short, "crlf": crlf(short)} {
		got := ParseOpticsText(in)
		a := got["fc1/1"]
		if a == nil || a.RxDBm != -40 || a.TxDBm != -4.22 || a.TempC != 31.7 {
			t.Errorf("%s fc1/1 %+v", name, a)
		}
		b := got["fc1/2"]
		if b == nil || math.Abs(b.TxDBm-10*math.Log10(0.5)) > 1e-9 || !math.IsNaN(b.RxDBm) {
			t.Errorf("%s fc1/2 (mW converted, N/A rx must not take thresholds) %+v", name, b)
		}
		if c := got["fc1/3"]; c == nil || c.RxDBm != -2 {
			t.Errorf("%s fc1/3 %+v", name, c)
		}
	}
}

func TestCoresTextForms(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	for name, in := range map[string]string{
		"vdc":   "VDC Module Instance Process-name PID Date(Year-Month-Day Time)\n--- ------ -------- ------------ --- -------------\n1  5  1  fspf  1524  2026-12-08 10:00:00\n",
		"novdc": "Module-num  Instance-num  Process-name  PID  Core-create-time\n----------  ------------  ------------  ---  ----------------\n5  1  fspf  1524  2026-12-08 10:00:00\n",
		"crlf":  crlf("Module Instance Process-name PID Date(Year-Month-Day Time)\n------ -------- ------------ --- -------------\n5  1  fspf  1524  2026-12-08 10:00:00\n"),
	} {
		h := &Health{Values: map[string]float64{}, Details: map[string]string{}}
		parseCoresText(in, h, &keySet{}, now)
		if h.Values["cores"] != 1 || !strings.Contains(h.Details["cores"], "fspf") {
			t.Errorf("%s: %v %v", name, h.Values, h.Details)
		}
	}
}

func TestZoneStatusInlineSession(t *testing.T) {
	in := "VSAN: 10 default-zone: deny distribute: full Interop: default\n    mode: enhanced merge-control: allow session: cli [netops1] hard-zoning: enabled\nVSAN: 20 default-zone: deny\n    session: none\n"
	h := &Health{Values: map[string]float64{}, Details: map[string]string{}}
	parseZoneStatusText(crlf(in), h, &keySet{})
	if h.Values["zone_locks"] != 1 || !strings.Contains(h.Details["zone"], "VSAN 10 (cli [netops1])") {
		t.Errorf("%v %v", h.Values, h.Details)
	}
}

func TestTopologyTextPortChannelSpace(t *testing.T) {
	in := "FC Topology for VSAN 10 :\r\n--------\r\n Interface  Peer Domain Peer Interface Peer IP Address(Switch Name)\r\n san-port-channel 3  0xef(239)  san-port-channel 4  10.1.1.1(mds-b01)\r\n fc1/5 0xef(239) fc2/5 10.1.1.1(mds-b01)\r\n"
	got := ParseTopologyText(in)
	if len(got) != 2 {
		t.Fatalf("%+v", got)
	}
}

func TestFlashTextMountOnLast(t *testing.T) {
	in := "Filesystem 1K-blocks Used Available Use% Mounted on\n/dev/root 409600 39896 369704 10 /\n/dev/sda3 3546848 856132 2510540 26 /bootflash\n"
	h := &Health{Values: map[string]float64{}, Details: map[string]string{}}
	parseFlashText(in, h, &keySet{})
	if _, ok := h.Values["bootflash_free_pct"]; !ok {
		t.Errorf("%v", h.Values)
	}
}
