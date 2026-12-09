package sim

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The round-3 connection modes change what the fake answers.
func TestSimConn3FaultModes(t *testing.T) {
	e := New(Small, 1)
	if a := pfAnswer(t, e.Unisphere(e.Scale.Unispheres-1), "GET", "/univmax/restapi/version", ""); strings.Contains(a, "Unauthorized") {
		t.Fatalf("without the mode: %s", a)
	}
	e.SetFaults(FaultUniWrongPassword)
	if a := pfAnswer(t, e.Unisphere(e.Scale.Unispheres-1), "GET", "/univmax/restapi/version", ""); !strings.Contains(a, `"httpStatusCode":401`) {
		t.Errorf("%s: %s", FaultUniWrongPassword, a)
	}
	e = New(Small, 1)
	e.SetFaults(FaultPFWrongPassword)
	if a := pfAnswer(t, e.PowerFlex(e.Scale.PowerFlex-1), "POST", "/rest/auth/login", `{}`); !strings.Contains(a, `"httpStatusCode":401`) {
		t.Errorf("%s: %s", FaultPFWrongPassword, a)
	}
	e = New(Small, 1)
	e.SetFaults(FaultUniConnClose)
	h := e.Unisphere(e.Scale.Unispheres - 1)
	cut := 0
	for i := 0; i < 4; i++ {
		if pfAnswerNoFatal(h, "/univmax/restapi/version") == "" {
			cut++
		}
	}
	if cut == 0 {
		t.Errorf("%s: no call cut", FaultUniConnClose)
	}
}

func pfAnswerNoFatal(h http.Handler, path string) string {
	srv := httptest.NewServer(h)
	defer srv.Close()
	resp, err := http.Get(srv.URL + path)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}
