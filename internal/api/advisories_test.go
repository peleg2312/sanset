package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/advisory"
)

type advDraftModel struct{ raw map[string]any }

func (d *advDraftModel) Name() string { return "drafter" }
func (d *advDraftModel) Extract(ctx context.Context, system, prompt string, tool Tool) (map[string]any, error) {
	return d.raw, nil
}
func (d *advDraftModel) Agent(context.Context, string, []ChatTurn, []Tool, ToolRunner) (string, []Step, error) {
	return "", nil, nil
}

func packBytes(t *testing.T, priv ed25519.PrivateKey, version string) []byte {
	t.Helper()
	files := advisory.SampleFiles()
	if err := advisory.SignFiles(files, advisory.Manifest{Name: "t", Version: version}, priv); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := advisory.WriteTarGz(files, &b); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func advSend(h http.Handler, method, path, ctype string, body []byte) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", ctype)
	h.ServeHTTP(rec, req)
	return rec
}

func TestAdvisoryUploadAndReview(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	for _, c := range []struct {
		editors string
		want    int
	}{{"nobody", 403}, {"everyone", 200}} {
		s, _ := settingsServer(t, c.editors)
		s.Snaps = &Snapshots{}
		s.Advisories = &AdvisoryConf{Store: &MemStore{}, Keys: func() ([]ed25519.PublicKey, error) { return []ed25519.PublicKey{pub}, nil }}
		h := s.Handler()
		if rec := advSend(h, "POST", "/api/advisories/pack", "application/octet-stream", packBytes(t, priv, "2026-12-01")); rec.Code != c.want {
			t.Fatalf("editors %s: upload %d %s", c.editors, rec.Code, rec.Body.String())
		}
		if c.want != 200 {
			continue
		}
		// Not signed by a trusted key, wrong type, older pack: refused.
		if rec := advSend(h, "POST", "/api/advisories/pack", "application/octet-stream", packBytes(t, other, "2026-12-02")); rec.Code != 400 || !strings.Contains(rec.Body.String(), "not signed by a trusted key") {
			t.Errorf("untrusted: %d %s", rec.Code, rec.Body.String())
		}
		if rec := advSend(h, "POST", "/api/advisories/pack", "multipart/form-data", packBytes(t, priv, "2026-12-02")); rec.Code != 415 {
			t.Errorf("form post: %d", rec.Code)
		}
		if rec := advSend(h, "POST", "/api/advisories/pack", "application/octet-stream", packBytes(t, priv, "2026-11-01")); rec.Code != 409 {
			t.Errorf("older pack: %d", rec.Code)
		}
		var v advisoriesResp
		if get(t, h, "/api/advisories", &v); v.Pack == nil || v.Pack.Rules != 7 || len(v.Docs) != 2 || v.Model != "" {
			t.Fatalf("view: %+v", v)
		}
		// No model: drafting says so; a hand-written rule can still be confirmed.
		if rec := advSend(h, "POST", "/api/advisories/docs/VMSA-2026-0021/draft", "application/json", nil); rec.Code != 503 {
			t.Errorf("draft without model: %d", rec.Code)
		}
		bad, _ := json.Marshal(advReview{Action: "confirm", Rule: &advisory.Rule{ID: "VMSA-2026-0021", Product: "esxi", Severity: "urgent", Title: "x", Affected: []advisory.Range{{Below: "8.0.3"}}}})
		if rec := advSend(h, "PUT", "/api/advisories/docs/VMSA-2026-0021", "application/json", bad); rec.Code != 400 {
			t.Errorf("invalid rule confirmed: %d", rec.Code)
		}
		// With a model: the draft waits, it is not matched, an admin confirms.
		s.AI = NewAssistant(&advDraftModel{raw: map[string]any{"applies": true, "id": "VMSA-2026-0021", "kind": "advisory", "vendor": "VMware", "product": "esxi",
			"title": "PSOD", "severity": "high", "summary": "s", "affected": []any{map[string]any{"from": "8.0", "to": "", "below": "8.0.3c", "prefix": ""}},
			"fixed_in": []any{"8.0.3c"}, "models": []any{}, "features": []any{}, "workaround": "", "evidence": "Affected: ESXi 8.0 before 8.0 Update 3c."}})
		rec := advSend(h, "POST", "/api/advisories/docs/VMSA-2026-0021/draft", "application/json", nil)
		var d advDraft
		json.Unmarshal(rec.Body.Bytes(), &d)
		if rec.Code != 200 || d.Status != "draft" || !d.EvidenceFound || d.Model != "drafter" {
			t.Fatalf("draft: %d %s", rec.Code, rec.Body.String())
		}
		st, _, _ := s.advisoryConf().load(context.Background(), true)
		if n := len(st.activeRules()); n != 7 {
			t.Errorf("a draft became active before review: %d rules", n)
		}
		ok, _ := json.Marshal(advReview{Action: "confirm"})
		if rec := advSend(h, "PUT", "/api/advisories/docs/VMSA-2026-0021", "application/json", ok); rec.Code != 200 {
			t.Fatalf("confirm: %d %s", rec.Code, rec.Body.String())
		}
		st, _, _ = s.advisoryConf().load(context.Background(), true)
		if n := len(st.activeRules()); n != 8 {
			t.Errorf("after confirm: %d rules", n)
		}
		// A newer pack keeps the review.
		if rec := advSend(h, "POST", "/api/advisories/pack", "application/octet-stream", packBytes(t, priv, "2026-12-15")); rec.Code != 200 {
			t.Fatalf("newer pack: %d", rec.Code)
		}
		st, _, _ = s.advisoryConf().load(context.Background(), true)
		if st.Drafts["VMSA-2026-0021"] == nil || st.Drafts["VMSA-2026-0021"].Status != "active" {
			t.Errorf("review lost on a new pack")
		}
	}
}

func TestJudgeSG(t *testing.T) {
	const g = 1 << 30
	mk := func(uNow, rNow, uBase, rBase, dNow, dBase, days float64) map[string]*qres {
		r := map[string]*qres{}
		for k, v := range map[string]float64{"uNow": uNow, "rNow": rNow, "uBase": uBase, "rBase": rBase, "dNow": dNow, "dBase": dBase} {
			r[k] = &qres{vals: map[string]float64{}}
			if v >= 0 {
				r[k].vals["A/SG"] = v
			}
		}
		r["first"] = &qres{vals: map[string]float64{"A/SG": float64(1e9) - days*86400}}
		r["firstD"] = &qres{vals: map[string]float64{}}
		return r
	}
	now := timeUnix(1e9)
	for _, c := range []struct {
		name string
		res  map[string]*qres
		want string
	}{
		{"jump", mk(780*g, 220*g, 150*g, 850*g, -1, -1, 30), "signal"},
		{"small group", mk(8*g, 2*g, 1*g, 9*g, -1, -1, 30), "normal"},
		{"watch", mk(280*g, 720*g, 150*g, 850*g, -1, -1, 30), "watch"},
		{"steady", mk(160*g, 840*g, 150*g, 850*g, -1, -1, 30), "normal"},
		{"learning", mk(780*g, 220*g, 150*g, 850*g, -1, -1, 5), "learning"},
		{"drr only", mk(-1, -1, -1, -1, 1.2, 3.5, 30), "signal"},
		{"drr low anyway", mk(-1, -1, -1, -1, 1.0, 1.2, 30), "normal"},
	} {
		got := judgeSG("A/SG", map[string]string{"array": "A", "sg": "SG"}, c.res, now)
		if got.Status != c.want {
			t.Errorf("%s: %s (%s), want %s", c.name, got.Status, got.Why, c.want)
		}
	}
	for raw, want := range map[string]string{"enabled": "protected", "dry_run": "learning", "disabled": "off", "enable_paused": "paused", "": "unknown", "evaluation": "learning"} {
		if got := arpState(raw); got != want {
			t.Errorf("arpState(%q) = %s, want %s", raw, got, want)
		}
	}
}

func timeUnix(s float64) time.Time { return time.Unix(int64(s), 0) }

func TestAdvNoVersionNote(t *testing.T) {
	for _, tc := range []struct {
		n    int
		from string
		want string
	}{
		{20, "the gateway's PowerFlex version, for every system behind it", "20 with no version yet (source: the gateway's PowerFlex version, for every system behind it)"},
		{1, "NX-OS release from show version", "1 with no version yet (source: NX-OS release from show version)"},
	} {
		if got := advNoVersionNote(tc.n, tc.from); got != tc.want {
			t.Errorf("got %q", got)
		}
	}
}
