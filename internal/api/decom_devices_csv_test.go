package api

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// The decommission device CSV keeps digit-only device ids and NAAs as text and
// never lets a name run as an Excel formula (as every other SANset CSV).
func TestDecomCSVCells(t *testing.T) {
	d := DecomDev{IO: ioNoData, Owner: "=HYPERLINK(\"x\")"}
	d.Ref, d.NAA = "00123", "60000970000197900412533030303130"
	w := httptest.NewRecorder()
	writeDecomCSV(w, &DecomResp{Name: "000197900412"}, []DecomDev{d})
	body := w.Body.String()
	for _, want := range []string{`"=""00123"""`, `"=""60000970000197900412533030303130"""`, `'=HYPERLINK`} {
		if !strings.Contains(body, want) {
			t.Errorf("csv lacks %s:\n%s", want, body)
		}
	}
}
