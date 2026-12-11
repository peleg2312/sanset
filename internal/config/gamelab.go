package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// GameLab is the game days lab mode (docs/gamedays.md, "Lab mode"): the
// only place SANset may change a system, and only a lab system listed here,
// with its own lab-only account. Off by default. The collectors never read it.
type GameLab struct {
	Enabled bool `yaml:"enabled" json:"enabled"`
	// AutoUndoMinutes: a game's changes are undone by themselves this long
	// after the first one (default 60, 5 to 240).
	AutoUndoMinutes int         `yaml:"auto_undo_minutes,omitempty" json:"auto_undo_minutes"`
	Systems         []LabSystem `yaml:"systems,omitempty" json:"systems"`
}

// LabSystem is one lab system SANset may change in a game. Name is the
// name SANset knows it by: the ONTAP cluster, the MDS switch or the vCenter.
type LabSystem struct {
	Name          string `yaml:"name" json:"name"`
	Type          string `yaml:"type" json:"type"` // ontap | mds | vcenter
	URL           string `yaml:"url" json:"url"`
	Username      string `yaml:"username" json:"username"`
	PasswordFile  string `yaml:"password_file,omitempty" json:"password_file"`
	PasswordEnv   string `yaml:"password_env,omitempty" json:"password_env"`
	CAFile        string `yaml:"ca_file,omitempty" json:"ca_file"`
	TLSServerName string `yaml:"tls_server_name,omitempty" json:"tls_server_name"`
	Insecure      bool   `yaml:"insecure_skip_verify,omitempty" json:"insecure_skip_verify"`
}

// GameLabOverlay is the part of game_lab the Settings screen may change.
type GameLabOverlay struct {
	Enabled         bool `yaml:"enabled" json:"enabled"`
	AutoUndoMinutes int  `yaml:"auto_undo_minutes,omitempty" json:"auto_undo_minutes"`
}

// LabTypes are the system types lab mode can change.
var LabTypes = []string{"ontap", "mds", "vcenter"}

var reLabName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

// AutoUndo is the auto-undo time in minutes, with the default.
func (g GameLab) AutoUndo() int {
	if g.AutoUndoMinutes <= 0 {
		return 60
	}
	return g.AutoUndoMinutes
}

// System finds a lab system by name and type ("" type: any).
func (g GameLab) System(name, typ string) (LabSystem, bool) {
	for _, s := range g.Systems {
		if s.Name == name && (typ == "" || s.Type == typ) {
			return s, true
		}
	}
	return LabSystem{}, false
}

// Password reads the lab account's secret at call time.
func (l LabSystem) Password() (string, error) {
	if l.PasswordFile != "" {
		b, err := os.ReadFile(l.PasswordFile)
		if err != nil {
			return "", fmt.Errorf("lab system %s: %w", l.Name, err)
		}
		p := strings.TrimRight(strings.TrimPrefix(string(b), "\ufeff"), "\r\n")
		if p == "" {
			return "", fmt.Errorf("lab system %s: password file %s is empty", l.Name, l.PasswordFile)
		}
		return p, nil
	}
	v, ok := os.LookupEnv(l.PasswordEnv)
	if !ok || v == "" {
		return "", fmt.Errorf("lab system %s: env %s is not set", l.Name, l.PasswordEnv)
	}
	return v, nil
}

func hostOf(u string) string {
	p, err := url.Parse(strings.TrimSpace(u))
	if err != nil {
		return ""
	}
	return strings.ToLower(p.Hostname())
}

// Validate checks the lab list, and that no lab system uses a source's
// account: a lab account is its own (other user name or other system, and
// never a source's password file or variable).
func (g GameLab) Validate(sources []Source) error {
	var errs []error
	if g.AutoUndoMinutes != 0 && (g.AutoUndoMinutes < 5 || g.AutoUndoMinutes > 240) {
		errs = append(errs, errors.New("game_lab: auto_undo_minutes must be 5 to 240"))
	}
	seen := map[string]bool{}
	for i, s := range g.Systems {
		at := fmt.Sprintf("game_lab: systems[%d] %s", i, s.Name)
		switch {
		case !reLabName.MatchString(s.Name):
			errs = append(errs, fmt.Errorf("%s: name: letters, digits, _ . - (the cluster, switch or vCenter name SANset shows)", at))
		case seen[s.Name]:
			errs = append(errs, fmt.Errorf("%s: name used twice", at))
		}
		seen[s.Name] = true
		ok := false
		for _, t := range LabTypes {
			ok = ok || s.Type == t
		}
		if !ok {
			errs = append(errs, fmt.Errorf("%s: type must be ontap, mds or vcenter", at))
		}
		if u, err := url.Parse(s.URL); err != nil || u.Scheme != "https" || u.Host == "" || (u.Path != "" && u.Path != "/") {
			errs = append(errs, fmt.Errorf("%s: url must be https://host[:port]", at))
		}
		if strings.TrimSpace(s.Username) == "" {
			errs = append(errs, fmt.Errorf("%s: username is required (a lab-only account)", at))
		}
		if (s.PasswordFile == "") == (s.PasswordEnv == "") {
			errs = append(errs, fmt.Errorf("%s: set password_file or password_env (one)", at))
		}
		for _, src := range sources {
			if s.PasswordFile != "" && src.PasswordFile != "" && filepath.Clean(s.PasswordFile) == filepath.Clean(src.PasswordFile) ||
				s.PasswordEnv != "" && s.PasswordEnv == src.PasswordEnv {
				errs = append(errs, fmt.Errorf("%s: uses the password of source %s: lab mode needs its own lab-only account", at, src.Name))
			}
			if h := hostOf(s.URL); h != "" && h == hostOf(src.URL) && strings.EqualFold(strings.TrimSpace(s.Username), strings.TrimSpace(src.Username)) {
				errs = append(errs, fmt.Errorf("%s: is source %s's account (%s on %s): lab mode needs its own lab-only account", at, src.Name, s.Username, h))
			}
		}
	}
	return errors.Join(errs...)
}
