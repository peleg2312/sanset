package api

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/peleg2312/sanset/internal/config"
)

// gameLabView is Settings > Game lab: on/off and the auto-undo time may be
// changed here; the lab systems and their accounts only in config.yaml.
type gameLabView struct {
	Enabled         bool            `json:"enabled"`
	AutoUndoMinutes int             `json:"auto_undo_minutes"`
	Systems         []gameLabSystem `json:"systems"`
	Kinds           []gameLabKind   `json:"kinds"`
}

type gameLabSystem struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	URL      string `json:"url"`
	Username string `json:"username"`
	Secret   string `json:"secret"` // where the password comes from (a file or a variable), never the password
}

type gameLabKind struct {
	Kind  string `json:"kind"`
	Type  string `json:"type"`
	Title string `json:"title"`
}

func gameLabOf(g config.GameLab) gameLabView {
	v := gameLabView{Enabled: g.Enabled, AutoUndoMinutes: g.AutoUndo(), Systems: []gameLabSystem{}, Kinds: gameLabKinds()}
	for _, l := range g.Systems {
		sec := "file " + l.PasswordFile
		if l.PasswordFile == "" {
			sec = "variable " + l.PasswordEnv
		}
		v.Systems = append(v.Systems, gameLabSystem{Name: l.Name, Type: l.Type, URL: l.URL, Username: l.Username, Secret: sec})
	}
	return v
}

// setGameLab saves lab mode on/off and the auto-undo time.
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
	if in.Enabled && len(before.GameLab.Systems) == 0 {
		return "", fmt.Errorf("game_lab: no lab systems are set in config.yaml (game_lab.systems): lab mode would have nothing to change")
	}
	if in.Enabled == before.GameLab.Enabled && in.AutoUndoMinutes == before.GameLab.AutoUndoMinutes {
		return "", nil
	}
	ov.GameLab = &in
	state := "off"
	if in.Enabled {
		state = "on"
	}
	g := config.GameLab{AutoUndoMinutes: in.AutoUndoMinutes}
	return fmt.Sprintf("Game lab mode %s, auto-undo after %d min", state, g.AutoUndo()), nil
}
