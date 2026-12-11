package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	gamelab "github.com/peleg2312/sanset/internal/gamelab/spec"
)

// gameLabView is Settings > Game lab: lab mode on/off, the auto-undo time
// and the lab systems (each with its lab-only account; the password is a
// key of the credentials Secret, as for sources, never typed into a save).
type gameLabView struct {
	Enabled         bool                `json:"enabled"`
	AutoUndoMinutes int                 `json:"auto_undo_minutes"`
	Systems         []config.LabSystem  `json:"systems"`
	Kinds           []gameLabKind       `json:"kinds"`
	SecretsDir      string              `json:"secrets_dir"`
	Sources         []gameLabSourceHint `json:"sources"` // the sources' hosts and accounts, so the screen warns before a save refuses one
}

type gameLabSourceHint struct {
	Name     string `json:"name"`
	URL      string `json:"url"`
	Username string `json:"username"`
}

type gameLabKind struct {
	Kind  string `json:"kind"`
	Type  string `json:"type"`
	Title string `json:"title"`
}

func gameLabOf(c *config.Config) gameLabView {
	g := c.GameLab
	v := gameLabView{Enabled: g.Enabled, AutoUndoMinutes: g.AutoUndo(), Systems: append([]config.LabSystem{}, g.Systems...), Kinds: gameLabKinds(),
		SecretsDir: cmp.Or(c.API.Settings.SecretsDir, "/etc/sanset/secrets"), Sources: []gameLabSourceHint{}}
	for _, s := range c.Sources {
		v.Sources = append(v.Sources, gameLabSourceHint{Name: s.Name, URL: s.URL, Username: s.Username})
	}
	return v
}

func cleanLab(in []config.LabSystem) []config.LabSystem {
	out := make([]config.LabSystem, 0, len(in))
	for _, l := range in {
		l.Name, l.Type, l.URL, l.Username = strings.TrimSpace(l.Name), strings.TrimSpace(l.Type), strings.TrimRight(strings.TrimSpace(l.URL), "/"), strings.TrimSpace(l.Username)
		l.PasswordFile, l.PasswordEnv, l.CAFile, l.TLSServerName = strings.TrimSpace(l.PasswordFile), strings.TrimSpace(l.PasswordEnv), strings.TrimSpace(l.CAFile), strings.TrimSpace(l.TLSServerName)
		out = append(out, l)
	}
	return out
}

// setGameLab saves lab mode on/off, the auto-undo time and, when sent, the
// lab systems (they then replace config.yaml's). Validate and CheckOverlay
// run on the result: lab-only accounts, passwords from the secrets folder.
func setGameLab(ov *config.Overlay, v json.RawMessage, reset bool, before *config.Config) (string, error) {
	if reset {
		if ov.GameLab == nil {
			return "", nil
		}
		ov.GameLab = nil
		return "Game lab back to config.yaml", nil
	}
	var in config.GameLabOverlay
	d := json.NewDecoder(strings.NewReader(string(v)))
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		return "", fmt.Errorf("game_lab: %w", err)
	}
	if in.AutoUndoMinutes != 0 && (in.AutoUndoMinutes < 5 || in.AutoUndoMinutes > 240) {
		return "", fmt.Errorf("game_lab: auto-undo must be 5 to 240 minutes")
	}
	if in.Systems != nil {
		l := cleanLab(*in.Systems)
		if len(l) > 50 {
			return "", errors.New("game_lab: at most 50 lab systems")
		}
		in.Systems = &l
	} else if ov.GameLab != nil {
		in.Systems = ov.GameLab.Systems // only on/off and the time sent: keep the systems saved here
	}
	systems := before.GameLab.Systems
	if in.Systems != nil {
		systems = *in.Systems
	}
	if in.Enabled && len(systems) == 0 {
		return "", errors.New("game_lab: add a lab system first: lab mode would have nothing to change")
	}
	newUndo := config.GameLab{AutoUndoMinutes: in.AutoUndoMinutes}.AutoUndo()
	if in.Enabled == before.GameLab.Enabled && newUndo == before.GameLab.AutoUndo() && slices.Equal(systems, before.GameLab.Systems) {
		return "", nil
	}
	ov.GameLab = &in
	var what []string
	if in.Enabled != before.GameLab.Enabled {
		what = append(what, map[bool]string{true: "lab mode on", false: "lab mode off"}[in.Enabled])
	}
	if newUndo != before.GameLab.AutoUndo() {
		what = append(what, fmt.Sprintf("auto-undo after %d min", newUndo))
	}
	if !slices.Equal(systems, before.GameLab.Systems) {
		what = append(what, labSystemsDiff(before.GameLab.Systems, systems))
	}
	return "Game lab: " + strings.Join(what, ", "), nil
}

func labSystemsDiff(old, cur []config.LabSystem) string {
	byName := map[string]config.LabSystem{}
	for _, l := range old {
		byName[l.Name] = l
	}
	var add, chg, del []string
	seen := map[string]bool{}
	for _, l := range cur {
		seen[l.Name] = true
		if o, ok := byName[l.Name]; !ok {
			add = append(add, l.Name)
		} else if o != l {
			chg = append(chg, l.Name)
		}
	}
	for _, l := range old {
		if !seen[l.Name] {
			del = append(del, l.Name)
		}
	}
	var p []string
	for _, x := range []struct {
		w string
		l []string
	}{{"added", add}, {"changed", chg}, {"removed", del}} {
		if len(x.l) > 0 {
			p = append(p, "lab system "+strings.Join(x.l, ", ")+" "+x.w)
		}
	}
	if len(p) == 0 {
		return "lab systems reordered"
	}
	return strings.Join(p, ", ")
}

// testGameLab checks one lab system as typed on the screen, with reads only:
// the account signs in, and the answer says what the system is. The checks a
// save makes run first, so the test never sends a source's or SANset's own
// password to the typed URL. A typed password is used for this test only
// and never stored.
func (s *Server) testGameLab(w http.ResponseWriter, r *http.Request) {
	sc := s.Settings
	if sc == nil {
		writeErr(w, http.StatusNotFound, errors.New("the Settings screen is off in this build"))
		return
	}
	if can, why, _ := s.canEditSettings(r); !can {
		writeErr(w, http.StatusForbidden, errors.New(why))
		return
	}
	var in struct {
		System   config.LabSystem `json:"system"`
		Password string           `json:"password"` // optional, this test only
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("bad request: %w", err))
		return
	}
	l := cleanLab([]config.LabSystem{in.System})[0]
	typed := in.Password != ""
	if typed && l.PasswordFile == "" && l.PasswordEnv == "" {
		l.PasswordFile = "/typed" // satisfies "one of the two" for the checks below; the typed password is used
	}
	base, ov, _, err := s.readSettings(r.Context())
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	cur := ov.Apply(base)
	if err := (config.GameLab{Systems: []config.LabSystem{l}}).Validate(cur.Sources); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if !typed || l.PasswordFile != "/typed" {
		if err := config.CheckOverlay(base, &config.Overlay{GameLab: &config.GameLabOverlay{Systems: &[]config.LabSystem{l}}}); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
	}
	sys, err := labSystem(l, !typed)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if typed {
		sys.Password = in.Password
	}
	ex, err := newLabExec(sys)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	t, ok := ex.(gamelab.Tester)
	if !ok {
		writeErr(w, http.StatusNotImplemented, errors.New("no test for this type"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	what, err := t.Test(ctx)
	_, _, user := s.canEditSettings(r)
	slog.Info("game lab connection test", "user", user, "system", l.Name, "type", l.Type, "url", l.URL, "ok", err == nil)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "detail": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "detail": what})
}
