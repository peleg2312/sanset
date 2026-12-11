package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/gameday"
)

// Detective mode outside the game files (docs/gamedays-review-2026-12-11.md,
// package B): a blind game's first screens show numbers, not conclusions.
// Per handler, the blind JSON holds no cause code, no cause words, and (What
// changed) no neighbour VM name.
func TestGameDayBlindPages(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e, h, srv := gameDemo(t)
	busy := map[string]bool{}
	for _, g := range e.Groups {
		if g.Hot > 0 || g.Base >= 1.8 || g.IOLimit > 0 {
			busy[g.Array+"/"+g.Name] = true
		}
	}
	raw := func(path string, hdr map[string]string) (int, string) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", path, nil)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	for _, id := range []string{"crowded-house", "midnight-copy", "lost-credits", "rebuild", "narrow-door", "quiet-throttle", "dirty-fibre"} {
		sc, ok := gameday.Get(id)
		if !ok || !sc.HasSim {
			continue
		}
		t.Run(id, func(t *testing.T) {
			var vm demo.VMInfo
			for _, v := range e.VMs {
				if v.Hot > 0 || v.OIO > 0 || v.Ready > 0 || busy[v.Array+"/"+v.Group] {
					continue
				}
				var p gamePlan
				if get(t, h, "/api/gameday/plan?mode=sim&scenario="+sc.ID+"&vm="+v.VC+"/"+v.Name, &p) == 200 && p.Fits {
					vm = v
					break
				}
			}
			if vm.Name == "" {
				t.Skipf("no VM fits %s", sc.ID)
			}
			var view gameView
			if c := post(t, h, "/api/gameday/runs", startReq{Scenario: sc.ID, Mode: "sim", VM: vm.VC + "/" + vm.Name, Blind: true}, &view); c != 200 {
				t.Fatalf("start: %d", c)
			}
			defer post(t, h, "/api/gameday/runs/"+view.Run.ID+"/stop", map[string]string{"status": "stopped"}, nil)
			full := view.Run.Vars
			if runs, err := srv.games().runs(t.Context()); err == nil {
				for _, g := range runs {
					if g.ID == view.Run.ID {
						full = g.Vars
					}
				}
			}
			hdr := map[string]string{practiceHeader: view.Run.ID}
			leak := func(what, body string, extra ...string) {
				t.Helper()
				l := strings.ToLower(body)
				for _, w := range append(append([]string{}, blindCauseWords...), extra...) {
					if w != "" && strings.Contains(l, strings.ToLower(w)) {
						i := strings.Index(l, strings.ToLower(w))
						t.Errorf("%s: blind JSON says %q: …%s…", what, w, body[max(0, i-80):min(len(body), i+80)])
					}
				}
			}
			// What changed on the VM page.
			c, body := raw("/api/vms/"+url.PathEscape(vm.VC)+"/"+url.PathEscape(vm.Name)+"/rises", hdr)
			if c != http.StatusOK {
				t.Fatalf("rises: %d", c)
			}
			leak("rises", body, `"Cause":"`+sc.Cause)
			if root := full["root"]; root != "" && root != vm.Name && strings.Contains(body, `"`+root+`"`) {
				t.Errorf("rises names the root VM %s: %s", root, body)
			}
			var rs VMRises
			_ = json.Unmarshal([]byte(body), &rs)
			for _, ch := range rs.Changes {
				if ch.Kind == "neighbour" && ch.VM != "" {
					t.Errorf("rises names neighbour %s", ch.VM)
				}
				if ch.IsUsual || ch.Usual != nil {
					t.Errorf("rises judges usual at this hour: %+v", ch)
				}
				if ch.Kind == "config" && (ch.Before != "" || ch.After != "" || ch.Object != "") {
					t.Errorf("rises names the setting: %+v", ch)
				}
			}
			// The fabric page, the congestion page and the port card's congestion cell.
			for _, p := range []string{"/api/fabric/health?limit=1000", "/api/fabric/congestion"} {
				c, body := raw(p, hdr)
				if c != http.StatusOK {
					t.Errorf("%s: %d", p, c)
					continue
				}
				leak(p, body, `"State":"drain"`, `"State":"busy"`, `"State":"errors"`, `"Cause":"slow-drain"`, `"Cause":"over-utilization"`)
			}
			// Health scores: every object's top issue, and the arrays' and hosts' deductions.
			var hs healthResp
			c, body = raw("/api/health/scores?limit=1000", hdr)
			if c != http.StatusOK {
				t.Fatalf("health: %d", c)
			}
			leak("health scores", body)
			_ = json.Unmarshal([]byte(body), &hs)
			n := 0
			for _, o := range hs.Scores {
				if o.Issues == 0 || o.Kind == hkSwitch && n > 20 {
					continue
				}
				n++
				c, body := raw("/api/health/scores/"+url.PathEscape(o.Kind)+"/"+o.Name, hdr)
				if c == http.StatusOK {
					leak("health "+o.Kind+" "+o.Name, body)
				}
			}
			// The LUN page's latency by layer: no delay center, no misaligned share.
			if naa := full["naa"]; naa != "" {
				c, body := raw("/api/luns/"+url.PathEscape(naa)+"/health", hdr)
				if c == http.StatusOK && (strings.Contains(body, `"Delay"`) || strings.Contains(body, `"Misaligned"`)) {
					t.Errorf("LUN health names the delay center or misaligned writes: %s", body)
				}
			}
			// Not blind, the same LUN names where ONTAP spends the time (LunPage why()).
			if sc.ID == "quiet-throttle" {
				post(t, h, "/api/gameday/runs/"+view.Run.ID+"/stop", map[string]string{"status": "stopped"}, nil)
				var open gameView
				if c := post(t, h, "/api/gameday/runs", startReq{Scenario: sc.ID, Mode: "sim", VM: vm.VC + "/" + vm.Name}, &open); c != 200 {
					t.Fatalf("start, not blind: %d", c)
				}
				defer post(t, h, "/api/gameday/runs/"+open.Run.ID+"/stop", map[string]string{"status": "stopped"}, nil)
				var dh DeviceHealth
				getH(t, h, "/api/luns/"+url.PathEscape(full["naa"])+"/health", map[string]string{practiceHeader: open.Run.ID}, &dh)
				found := false
				for _, v := range dh.Volumes {
					found = found || v.Platform == "netapp" && v.Delay != "" && v.DelayMs != nil && *v.DelayMs >= 1
				}
				if !found {
					t.Errorf("quiet-throttle, not blind: no delay center on the LUN: %+v", dh.Volumes)
				}
			}
		})
	}
}
