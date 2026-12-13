package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/mds"
)

// SettingsConf turns on the Settings screen. SANset changes only its own
// config there (sources to read, thresholds, owner rules, the AI gateway);
// it never writes to a source system.
type SettingsConf struct {
	// Base is config.yaml as written (no defaults), read fresh each time so
	// a ConfigMap update is seen.
	Base    func() (*config.Config, error)
	Store   SettingsStore
	Editors string // config.EditorsAdmins (default), EditorsEveryone, EditorsNobody
	Demo    bool   // browser demo: anyone edits, nothing leaves the tab
	// Apply takes a saved config in this process at once; other pods pick
	// the overlay up from the mounted ConfigMap within about a minute.
	Apply func(*config.Config)
	// Creds takes passwords typed on Settings > Sources (the credentials
	// Secret, or the secrets folder in one-process mode); nil: only files.
	Creds CredStore

	mu    sync.Mutex // one save at a time in this process
	tests signInTests
}

// SourceSetting is one source as the screen edits it. Fields the screen does
// not show (Aria stat keys, MDS commands, Unisphere categories...) are kept
// from the current config on save.
type SourceSetting struct {
	Name              string  `json:"name"`
	Type              string  `json:"type"`
	URL               string  `json:"url"`
	Username          string  `json:"username"`
	PasswordFile      string  `json:"password_file"`
	PasswordEnv       string  `json:"password_env"`
	AuthSource        string  `json:"auth_source"`
	CAFile            string  `json:"ca_file"`
	Insecure          bool    `json:"insecure"`
	Disabled          bool    `json:"disabled"`
	Interval          string  `json:"interval"`
	MaxSessions       int     `json:"max_sessions"`
	MaxCallsPerSecond float64 `json:"max_calls_per_second"`
	Fabric            string  `json:"fabric"`
	Zones             *bool   `json:"zones"`
	// VSANFabrics: an MDS that carries both fabrics, one per VSAN: "10=A 20=B".
	// Empty = each VSAN's fabric is detected (docs/vsan-fabrics.md).
	VSANFabrics   string   `json:"vsan_fabrics"`
	Arrays        []string `json:"arrays"`
	DeviceMetrics bool     `json:"device_metrics"` // Unisphere: per-device latency and IOPS every 5 minutes
	UCSMode       string   `json:"ucs_mode"`
	// ontap-rest: when Harvest also reports the cluster, whose numbers win (direct or harvest).
	ONTAPPrefer string `json:"ontap_prefer,omitempty"`
	// Unisphere: performance numbers from poll, telemetry or auto, and per-array overrides (docs/powermax-telemetry.md).
	PerfSource       string            `json:"perf_source,omitempty"`
	PerfSourceArrays map[string]string `json:"perf_source_arrays,omitempty"`
	// kuparashit API: token instead of a password, header and download paths.
	TokenFile   string `json:"token_file"`
	TokenEnv    string `json:"token_env"`
	TokenHeader string `json:"token_header"`
	ESXPath     string `json:"esx_path"`
	VMsPath     string `json:"vms_path"`
	DSPath      string `json:"ds_path"`
	Site        string `json:"site"` // its data center (docs/sites.md)
	// OpenShift with a username: the OAuth server's authorize URL (empty = found) and its CA.
	OAuthURL    string `json:"oauth_url,omitempty"`
	OAuthCAFile string `json:"oauth_ca_file,omitempty"`
	// Was is the name the source had when the screen loaded it, so a
	// rename keeps the fields the screen does not show (Aria stat keys,
	// MDS commands, budget retries, TLS server name...). Empty: new.
	Was string `json:"was,omitempty"`
	// Password: typed on the screen, write-only (settings_passwords.go).
	// Never sent back; on save it goes to the credentials Secret and the
	// source's password_file (token_file) is set to its key.
	Password string `json:"password,omitempty"`
}

func toSetting(s config.Source) SourceSetting {
	out := SourceSetting{Name: s.Name, Type: s.Type, URL: s.URL, Username: s.Username, PasswordFile: s.PasswordFile,
		PasswordEnv: s.PasswordEnv, AuthSource: s.AuthSource, CAFile: s.CAFile, Insecure: s.InsecureSkipVerify,
		Disabled: s.Disabled, MaxSessions: s.Budget.MaxSessions, MaxCallsPerSecond: s.Budget.MaxCallsPerSecond,
		Fabric: s.MDS.Fabric, Zones: s.MDS.Zones, VSANFabrics: formatVSANFabrics(s.MDS.VSANFabrics), Arrays: s.Unisphere.Arrays, DeviceMetrics: s.Unisphere.DeviceMetrics, UCSMode: s.UCS.Mode,
		OAuthURL: s.OCP.OAuthURL, OAuthCAFile: s.OCP.OAuthCAFile,
		TokenFile: s.TokenFile, TokenEnv: s.TokenEnv, TokenHeader: s.Kup.TokenHeader, ESXPath: s.Kup.ESXPath, VMsPath: s.Kup.VMsPath, DSPath: s.Kup.DSPath, Was: s.Name}
	if s.Interval.Duration > 0 {
		out.Interval = shortDur(s.Interval.Duration)
	}
	if out.Arrays == nil {
		out.Arrays = []string{}
	}
	out.Site = s.Site
	if s.Type == config.TypeUnisphere {
		out.PerfSource, out.PerfSourceArrays = s.Unisphere.PerfSource, s.Unisphere.PerfSourceArrays
	}
	if s.Type == config.TypeONTAPRest {
		out.ONTAPPrefer = s.ONTAP.Prefer
	}
	return out
}

func fromSetting(in SourceSetting, prev *config.Source) (config.Source, error) {
	var s config.Source
	if prev != nil && prev.Type == in.Type {
		s = *prev
	}
	s.Name, s.Type, s.URL = strings.TrimSpace(in.Name), in.Type, strings.TrimRight(strings.TrimSpace(in.URL), "/")
	s.Username, s.PasswordFile, s.PasswordEnv = strings.TrimSpace(in.Username), strings.TrimSpace(in.PasswordFile), strings.TrimSpace(in.PasswordEnv)
	s.AuthSource, s.CAFile, s.InsecureSkipVerify, s.Disabled = in.AuthSource, strings.TrimSpace(in.CAFile), in.Insecure, in.Disabled
	s.Budget.MaxSessions, s.Budget.MaxCallsPerSecond = in.MaxSessions, in.MaxCallsPerSecond
	s.Site = strings.TrimSpace(in.Site)
	s.Interval = config.Duration{}
	if v := strings.TrimSpace(in.Interval); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return s, fmt.Errorf("source %q: interval %q: use a duration like 5m or 1h", s.Name, v)
		}
		s.Interval.Duration = d
	}
	switch s.Type {
	case config.TypeMDS:
		s.MDS.Fabric, s.MDS.Zones = in.Fabric, in.Zones
		vf, err := parseVSANFabrics(in.VSANFabrics)
		if err != nil {
			return s, fmt.Errorf("source %q: VSAN fabrics: %w", s.Name, err)
		}
		s.MDS.VSANFabrics = vf
	case config.TypeUnisphere:
		s.Unisphere.Arrays = slices.DeleteFunc(slices.Clone(in.Arrays), func(a string) bool { return strings.TrimSpace(a) == "" })
		if len(s.Unisphere.Arrays) == 0 {
			s.Unisphere.Arrays = nil
		}
		s.Unisphere.DeviceMetrics = in.DeviceMetrics
		s.Unisphere.PerfSource, s.Unisphere.PerfSourceArrays = perfSourceIn(in)
	case config.TypeONTAPRest:
		s.ONTAP.Prefer = ""
		if in.ONTAPPrefer == config.ONTAPPreferHarvest {
			s.ONTAP.Prefer = config.ONTAPPreferHarvest
		}
	case config.TypeUCS:
		if s.UCS.Mode != in.UCSMode {
			s.UCS.Endpoint = "" // the default endpoint of the new mode
		}
		s.UCS.Mode = in.UCSMode
	case config.TypeOCP:
		s.OCP.OAuthURL, s.OCP.OAuthCAFile = strings.TrimSpace(in.OAuthURL), strings.TrimSpace(in.OAuthCAFile)
		if s.Username == "" { // token sign-in: the OAuth options do not apply
			s.OCP.OAuthURL, s.OCP.OAuthCAFile = "", ""
		}
	case config.TypeKuparashit:
		s.TokenFile, s.TokenEnv = strings.TrimSpace(in.TokenFile), strings.TrimSpace(in.TokenEnv)
		s.Username = ""
		s.Kup.TokenHeader = strings.TrimSpace(in.TokenHeader)
		s.Kup.ESXPath, s.Kup.VMsPath, s.Kup.DSPath = strings.TrimSpace(in.ESXPath), strings.TrimSpace(in.VMsPath), strings.TrimSpace(in.DSPath)
	case config.TypeVAST:
		// An API token (no user name), or a user name with its password.
		s.TokenFile, s.TokenEnv = strings.TrimSpace(in.TokenFile), strings.TrimSpace(in.TokenEnv)
		if s.TokenFile != "" || s.TokenEnv != "" {
			s.Username, s.PasswordFile, s.PasswordEnv = "", "", ""
		}
	}
	if s.Type != config.TypeKuparashit && s.Type != config.TypeVAST {
		s.TokenFile, s.TokenEnv = "", ""
	}
	return s, nil
}

type fixedSetting struct {
	Group string `json:"group"`
	Name  string `json:"name"`
	Value string `json:"value"`
}

type settingsResp struct {
	CanEdit bool   `json:"can_edit"`
	Why     string `json:"why,omitempty"` // why not
	// EditUntil: when this person's settings rights end (unix ms). Always 0
	// now: an admin can edit for the whole session.
	EditUntil  int64                  `json:"edit_until,omitempty"`
	Demo       bool                   `json:"demo"`
	Where      string                 `json:"where"`
	Version    string                 `json:"version"`
	Changed    []string               `json:"changed"` // sections set on this screen (not from config.yaml)
	Sources    []SourceSetting        `json:"sources"`
	Sites      []config.Site          `json:"sites"`          // Settings > Sites (settings_sites.go)
	NetAppEx   []config.NetAppExclude `json:"netapp_exclude"` // Settings > NetApp (settings_netapp.go)
	Owners     []config.OwnerRule     `json:"owners"`
	Checks     []config.CheckIgnore   `json:"checks"`
	Expiries   []config.Expiry        `json:"expiries"`        // licences, contracts (docs/expiry.md)
	Golden     []config.GoldenRule    `json:"golden"`          // golden config rules in effect (config backup)
	GoldenDef  []config.GoldenRule    `json:"golden_defaults"` // the built-in rules, used when none are set
	Thresholds config.Thresholds      `json:"thresholds"`      // in effect
	Defaults   config.Thresholds      `json:"defaults"`
	AI         config.AIOverlay       `json:"ai"`
	AIKey      bool                   `json:"ai_key"` // a key file is set in config.yaml
	Fixed      []fixedSetting         `json:"fixed"`  // shown, changed only in config.yaml / Helm values
	History    []config.Change        `json:"history"`
	Metrics    metricsView            `json:"metrics"`  // metrics database: deployed and planned
	Auth       authView               `json:"auth"`     // sign-in
	Brain      config.Brain           `json:"brain"`    // the team brain in GitLab (brain.go)
	GameLab    gameLabView            `json:"game_lab"` // Settings > Game lab (settings_gamelab.go)
	Ticket     ticketView             `json:"ticket"`   // Settings > Tickets (settings_ticket.go)
	Error      string                 `json:"error,omitempty"`
	// Creds: where a password typed on Sources goes ("" = typing is off,
	// only password_file paths); SecretsDir: where the collector sees it.
	Creds      string `json:"creds,omitempty"`
	SecretsDir string `json:"secrets_dir"`
}

func (s *Server) canEditSettings(r *http.Request) (bool, string, string) {
	sc := s.Settings
	user := "anonymous"
	if s.Auth != nil {
		if ses, ok := s.Auth.Session(r); ok {
			user = ses.User
			if sc.Demo || sc.Editors == config.EditorsEveryone {
				return true, "", user
			}
			if sc.Editors == config.EditorsNobody {
				return false, "Settings are view-only here (api.settings.editors is nobody).", user
			}
			if ses.Admin {
				return true, "", user
			}
			if ses.AdminEnded != "" {
				return false, ses.AdminEnded, user
			}
			return false, "Only members of the SANset admin group (api.auth.admin_group) can change settings.", user
		}
	}
	switch {
	case sc.Demo:
		return true, "", "demo"
	case sc.Editors == config.EditorsEveryone:
		return true, "", user
	case sc.Editors == config.EditorsNobody:
		return false, "Settings are view-only here (api.settings.editors is nobody).", user
	}
	return false, "Set sign-in first (Sign-in tab). Then admins can change settings.", user
}

// editUntil is 0: an admin's settings rights last the whole session (they
// used to end 15 minutes after sign-in).
func (s *Server) editUntil(*http.Request, bool) int64 { return 0 }

func (s *Server) readSettings(ctx context.Context) (*config.Config, *config.Overlay, string, error) {
	base, err := s.Settings.Base()
	if err != nil {
		return nil, nil, "", err
	}
	data, ver, err := s.Settings.Store.Read(ctx)
	if err != nil {
		return nil, nil, "", err
	}
	ov, err := config.ParseOverlay(data)
	if err != nil {
		return nil, nil, "", err
	}
	return base, ov, ver, nil
}

func (s *Server) settingsView(r *http.Request, base *config.Config, ov *config.Overlay, ver string) *settingsResp {
	sc := s.Settings
	can, why, _ := s.canEditSettings(r)
	out := &settingsResp{CanEdit: can, Why: why, EditUntil: s.editUntil(r, can), Demo: sc.Demo, Where: sc.Store.Where(), Version: ver,
		Changed: ov.Sections(), Defaults: config.DefaultThresholds, History: []config.Change{}, Metrics: buildMetricsView(base, ov)}
	if s.Metrics != nil {
		out.Metrics.Replicas = s.Metrics.Replica.Found()
	}
	raw := ov.Apply(base)
	eff, err := config.Effective(raw)
	if err != nil {
		out.Error = err.Error()
		eff, _ = config.Effective(base)
	}
	if eff == nil {
		eff = raw
	}
	out.Sources = make([]SourceSetting, len(raw.Sources))
	for i, src := range raw.Sources {
		out.Sources[i] = toSetting(src)
	}
	out.Sites = eff.Sites
	if out.Sites == nil {
		out.Sites = []config.Site{}
	}
	out.NetAppEx = append([]config.NetAppExclude{}, raw.NetAppExclude...)
	out.GameLab = gameLabOf(raw)
	out.SecretsDir = firstNonEmpty(base.API.Settings.SecretsDir, "/etc/sanset/secrets")
	if sc.Creds != nil {
		out.Creds = sc.Creds.Where()
	}
	out.Ticket = ticketViewOf(raw.API.Ticket)
	out.Owners = raw.API.Owners
	if out.Owners == nil {
		out.Owners = []config.OwnerRule{}
	}
	out.Checks = raw.API.CheckIgnores
	if out.Checks == nil {
		out.Checks = []config.CheckIgnore{}
	}
	out.Expiries = raw.API.Expiries
	if out.Expiries == nil {
		out.Expiries = []config.Expiry{}
	}
	out.Golden = raw.API.GoldenRules
	if out.Golden == nil {
		out.Golden = []config.GoldenRule{}
	}
	out.GoldenDef = mds.DefaultGoldenRules
	out.Thresholds = eff.API.Thresholds
	out.AI = config.AIOverlay{BaseURL: raw.API.AI.BaseURL, Model: raw.API.AI.Model, KeyHeader: raw.API.AI.KeyHeader, Insecure: raw.API.AI.InsecureSkipVerify,
		Off: raw.API.AI.Off, Disabled: append([]string{}, raw.API.AI.DisabledFeatures...),
		TokensPerDay: raw.API.AI.TokensPerDay, DeniedTools: append([]string{}, raw.API.AI.DeniedTools...)}
	bg := raw.API.AI.Background
	out.AI.Background = &bg
	out.AIKey = raw.API.AI.KeyFile != ""
	out.Brain = raw.Brain
	out.Brain.Ref = firstNonEmpty(out.Brain.Ref, "main")
	if out.Brain.Servers == nil {
		out.Brain.Servers = []config.BrainServer{}
	}
	if out.Brain.Docs == nil {
		out.Brain.Docs = []string{}
	}
	for i := len(ov.History) - 1; i >= 0; i-- {
		out.History = append(out.History, ov.History[i])
	}
	onOff := func(on bool, s string) string {
		if !on {
			return "off"
		}
		return s
	}
	a := eff.API.Auth
	out.Auth = toAuthView(raw.API.Auth)
	out.Auth.CanEdit, out.Auth.Why, _ = s.canEditAuth(r, out.Auth.On)
	ttl := "off"
	if a.Enabled() {
		ttl = a.SessionTTL.Duration.String()
	}
	out.Fixed = []fixedSetting{
		{"Sign-in", "Session length", ttl},
		{"Metrics", "Read from (VictoriaMetrics or vmauth)", onOff(eff.API.VMAuthURL != "", eff.API.VMAuthURL)},
		{"Metrics", "Collector writes to (vmagent)", onOff(eff.Collector.VMAgentURL != "", eff.Collector.VMAgentURL)},
		{"Topology", "Snapshot from", firstNonEmpty(eff.API.CollectorURL, eff.API.TopologyPath, "not set")},
		{"AI", "MCP server for AI clients (/mcp)", onOff(eff.API.MCP.TokensFile != "", "on")},
		{"Settings", "Saved in", sc.Store.Where()},
	}
	return out
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	if s.Settings == nil {
		writeErr(w, http.StatusNotFound, errors.New("the Settings screen is off in this build"))
		return
	}
	base, ov, ver, err := s.readSettings(r.Context())
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	writeJSON(w, s.settingsView(r, base, ov, ver))
}

// putSettings saves one section (PUT) or hands it back to config.yaml (DELETE).
func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) {
	sc := s.Settings
	if sc == nil {
		writeErr(w, http.StatusNotFound, errors.New("the Settings screen is off in this build"))
		return
	}
	if r.PathValue("section") == "auth" {
		s.putAuth(w, r)
		return
	}
	can, why, user := s.canEditSettings(r)
	if !can {
		writeErr(w, http.StatusForbidden, errors.New(why))
		return
	}
	reset := r.Method == http.MethodDelete
	if !reset && !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		writeErr(w, http.StatusUnsupportedMediaType, errors.New("send JSON"))
		return
	}
	var in struct {
		Version string          `json:"version"`
		Value   json.RawMessage `json:"value"`
	}
	if reset {
		in.Version = r.URL.Query().Get("version")
	} else if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("bad request: %w", err))
		return
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	base, ov, ver, err := s.readSettings(r.Context())
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	if in.Version != ver {
		writeErr(w, http.StatusConflict, ErrSettingsConflict)
		return
	}
	section := r.PathValue("section")
	before := ov.Apply(base)
	var typed *typedPasswords // passwords typed on Sources (settings_passwords.go)
	if section == "sources" && !reset {
		if typed, err = s.takePasswords(&in.Value, before); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
	}
	what, err := setSection(ov, section, in.Value, reset, before)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if tw := typed.what(); tw != "" {
		what = strings.TrimPrefix(what+"; "+tw, "; ")
	}
	if section == "sources" || section == "sites" {
		ov.StampSources(base) // config.yaml as it is now (config/settings_sources.go)
	}
	if section == "checks" && ov.Checks != nil {
		for i := range *ov.Checks { // who accepted each finding, as the history records edits
			if (*ov.Checks)[i].By == "" {
				(*ov.Checks)[i].By = user
			}
		}
	}
	if err := config.CheckOverlay(base, ov); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if section == "metrics" && !reset && what != "" { // applies live: test it first
		if err := s.verifyMetrics(r.Context(), *ov.Metrics); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
	}
	eff, err := config.Effective(ov.Apply(base))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if what == "" { // nothing changed: show what is stored, save nothing
		if base, ov, ver, err = s.readSettings(r.Context()); err != nil {
			writeErr(w, http.StatusServiceUnavailable, err)
			return
		}
		writeJSON(w, s.settingsView(r, base, ov, ver))
		return
	}
	ov.History = append(ov.History, config.Change{At: time.Now().UTC().Truncate(time.Second), User: user, What: what})
	if n := len(ov.History); n > config.MaxHistory {
		ov.History = ov.History[n-config.MaxHistory:]
	}
	data, err := config.MarshalOverlay(ov)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if len(data) > config.MaxOverlayBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, config.ErrOverlayTooBig)
		return
	}
	if typed != nil && len(typed.put) > 0 { // the Secret first: the saved path then names a key that exists
		if err := sc.Creds.Put(r.Context(), typed.put); err != nil {
			slog.Error("settings: could not save typed passwords", "user", user, "sources", typed.names, "err", err)
			writeErr(w, http.StatusBadGateway, fmt.Errorf("the password was not saved (nothing changed): %w", err))
			return
		}
		slog.Info("settings: typed passwords saved", "user", user, "sources", typed.names, "where", sc.Creds.Where())
	}
	nv, err := sc.Store.Write(r.Context(), data, ver)
	if errors.Is(err, ErrSettingsConflict) {
		writeErr(w, http.StatusConflict, err)
		return
	}
	if err != nil {
		slog.Error("settings: save failed", "user", user, "err", err)
		writeErr(w, http.StatusBadGateway, fmt.Errorf("could not save: %w", err))
		return
	}
	slog.Info("settings changed", "user", user, "section", section, "what", what, "where", sc.Store.Where())
	if section == "sources" {
		s.dropOrphans(r.Context(), before, ov.Apply(base), base)
	}
	if sc.Apply != nil {
		sc.Apply(eff)
	}
	writeJSON(w, s.settingsView(r, base, ov, nv))
}

// setSection changes one overlay section and says what changed ("" = nothing).
func setSection(ov *config.Overlay, section string, v json.RawMessage, reset bool, before *config.Config) (string, error) {
	dec := func(dst any) error {
		d := json.NewDecoder(strings.NewReader(string(v)))
		d.DisallowUnknownFields()
		if err := d.Decode(dst); err != nil {
			return fmt.Errorf("%s: %w", section, err)
		}
		return nil
	}
	switch section {
	case "sites":
		return setSites(ov, v, reset, before)
	case "netapp_exclude":
		return setNetAppExclude(ov, v, reset, before)
	case "game_lab":
		return setGameLab(ov, v, reset, before)
	case "ticket":
		return setTicketSection(ov, v, reset, before) // settings_ticket.go
	case "sources":
		if reset {
			if ov.Sources == nil {
				return "", nil
			}
			ov.Sources = nil
			return "Sources back to config.yaml", nil
		}
		var in []SourceSetting
		if err := dec(&in); err != nil {
			return "", err
		}
		prev := map[string]*config.Source{}
		for i := range before.Sources {
			prev[before.Sources[i].Name] = &before.Sources[i]
		}
		names := map[string]bool{}
		for _, si := range in {
			names[strings.TrimSpace(si.Name)] = true
		}
		out := make([]config.Source, 0, len(in))
		renamed := map[string]string{} // new name -> old name
		for _, si := range in {
			p := prev[si.Name]
			// A renamed source keeps what the screen does not show. Not
			// when another source now has the old name: that one keeps it.
			if w := si.Was; w != "" && w != strings.TrimSpace(si.Name) && prev[w] != nil && !names[w] {
				p = prev[w]
				renamed[strings.TrimSpace(si.Name)] = w
			}
			src, err := fromSetting(si, p)
			if err != nil {
				return "", err
			}
			out = append(out, src)
		}
		ov.Sources = &out
		return diffSources(before.Sources, out, renamed), nil
	case "owners":
		if reset {
			if ov.Owners == nil {
				return "", nil
			}
			ov.Owners = nil
			return "Owner rules back to config.yaml", nil
		}
		var in []config.OwnerRule
		if err := dec(&in); err != nil {
			return "", err
		}
		if in == nil {
			in = []config.OwnerRule{}
		}
		if slices.Equal(in, before.API.Owners) {
			return "", nil
		}
		ov.Owners = &in
		return fmt.Sprintf("Owner rules: %d rule%s", len(in), plural(len(in))), nil
	case "checks":
		if reset {
			if ov.Checks == nil {
				return "", nil
			}
			ov.Checks = nil
			return "Health check ignores back to config.yaml", nil
		}
		var in []config.CheckIgnore
		if err := dec(&in); err != nil {
			return "", err
		}
		if in == nil {
			in = []config.CheckIgnore{}
		}
		for i, c := range in {
			if c.Check == "" || c.Object == "" || strings.TrimSpace(c.Reason) == "" {
				return "", fmt.Errorf("checks[%d]: check, object and reason are required", i)
			}
		}
		if slices.Equal(in, before.API.CheckIgnores) {
			return "", nil
		}
		ov.Checks = &in
		return fmt.Sprintf("Health check ignores: %d", len(in)), nil
	case "expiries":
		if reset {
			if ov.Expiries == nil {
				return "", nil
			}
			ov.Expiries = nil
			return "End dates back to config.yaml", nil
		}
		var in []config.Expiry
		if err := dec(&in); err != nil {
			return "", err
		}
		if in == nil {
			in = []config.Expiry{}
		}
		for i := range in {
			in[i].Name, in[i].Ends = strings.TrimSpace(in[i].Name), strings.TrimSpace(in[i].Ends)
			if in[i].Name == "" {
				return "", fmt.Errorf("expiries[%d]: name is required", i)
			}
			if _, err := in[i].EndTime(); err != nil {
				return "", fmt.Errorf("expiries[%d] %s: ends must be a date like 2027-03-31", i, in[i].Name)
			}
		}
		if slices.Equal(in, before.API.Expiries) {
			return "", nil
		}
		ov.Expiries = &in
		return fmt.Sprintf("End dates: %d", len(in)), nil
	case "golden":
		if reset {
			if ov.Golden == nil {
				return "", nil
			}
			ov.Golden = nil
			return "Golden config rules back to config.yaml", nil
		}
		var in []config.GoldenRule
		if err := dec(&in); err != nil {
			return "", err
		}
		if in == nil {
			in = []config.GoldenRule{}
		}
		for i := range in {
			in[i].Name, in[i].Fabric = strings.TrimSpace(in[i].Name), strings.ToUpper(strings.TrimSpace(in[i].Fabric))
			if in[i].Name == "" || strings.TrimSpace(in[i].Match) == "" {
				return "", fmt.Errorf("golden[%d]: name and match are required", i)
			}
			if f := in[i].Fabric; f != "" && f != "A" && f != "B" {
				return "", fmt.Errorf("golden[%d]: fabric must be A, B or empty", i)
			}
		}
		if slices.Equal(in, before.API.GoldenRules) {
			return "", nil
		}
		ov.Golden = &in
		return fmt.Sprintf("Golden config rules: %d", len(in)), nil
	case "thresholds":
		if reset {
			if ov.Thresholds == nil {
				return "", nil
			}
			ov.Thresholds = nil
			return "Thresholds back to config.yaml", nil
		}
		var in config.Thresholds
		if err := dec(&in); err != nil {
			return "", err
		}
		old := before.API.Thresholds
		if old == (config.Thresholds{}) {
			old = config.DefaultThresholds
		}
		what := diffThresholds(old, in)
		if what == "" {
			return "", nil
		}
		ov.Thresholds = &in
		return what, nil
	case "metrics":
		return setMetricsSection(ov, v, reset)
	case "brain":
		return setBrainSection(ov, v, reset, before)
	case "ai":
		if reset {
			if ov.AI == nil {
				return "", nil
			}
			ov.AI = nil
			return "AI gateway back to config.yaml", nil
		}
		var in config.AIOverlay
		if err := dec(&in); err != nil {
			return "", err
		}
		in.BaseURL = strings.TrimRight(strings.TrimSpace(in.BaseURL), "/")
		if in.BaseURL != "" && !strings.HasPrefix(in.BaseURL, "https://") && !strings.HasPrefix(in.BaseURL, "http://") {
			return "", errors.New("ai: base URL must start with https:// or http://")
		}
		if h := in.KeyHeader; h != "" && h != "x-api-key" && h != "bearer" {
			return "", errors.New("ai: key header must be x-api-key or bearer")
		}
		var dis []string
		for _, f := range in.Disabled {
			if !slices.ContainsFunc(AIFeatures, func(x struct{ Key, Label string }) bool { return x.Key == f }) {
				return "", fmt.Errorf("ai: unknown feature %q", f)
			}
			if !slices.Contains(dis, f) {
				dis = append(dis, f)
			}
		}
		slices.Sort(dis)
		in.Disabled = dis
		if err := checkAIDuty(&in); err != nil {
			return "", err
		}
		cur := before.API.AI
		curDis := slices.Sorted(slices.Values(cur.DisabledFeatures))
		if in.BaseURL == cur.BaseURL && in.Model == cur.Model && in.KeyHeader == cur.KeyHeader && in.Insecure == cur.InsecureSkipVerify &&
			in.Off == cur.Off && slices.Equal(in.Disabled, curDis) && in.TokensPerDay == cur.TokensPerDay &&
			slices.Equal(in.DeniedTools, slices.Sorted(slices.Values(cur.DeniedTools))) && (in.Background == nil || *in.Background == cur.Background) {
			return "", nil
		}
		ov.AI = &in
		what := "AI gateway: " + firstNonEmpty(in.BaseURL, "off") + ", model " + firstNonEmpty(in.Model, "default")
		switch {
		case in.Off:
			what += ", AI off"
		case len(in.Disabled) > 0:
			what += ", off for " + strings.Join(in.Disabled, ", ")
		}
		return what, nil
	}
	return "", fmt.Errorf("unknown section %q", section)
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func diffSources(old, cur []config.Source, renamed map[string]string) string {
	om := map[string]config.Source{}
	for _, s := range old {
		om[s.Name] = s
	}
	var added, changed, paused, resumed, moved []string
	seen := map[string]bool{}
	for _, s := range cur {
		seen[s.Name] = true
		o, ok := om[s.Name]
		if w, re := renamed[s.Name]; re {
			seen[w] = true
			moved = append(moved, w+" to "+s.Name)
			o, ok = om[w], true
			o.Name = s.Name
		}
		switch {
		case !ok:
			added = append(added, s.Name)
		case o.Disabled != s.Disabled && s.Disabled:
			paused = append(paused, s.Name)
		case o.Disabled != s.Disabled:
			resumed = append(resumed, s.Name)
		default:
			ob, _ := json.Marshal(o)
			nb, _ := json.Marshal(s)
			if string(ob) != string(nb) {
				changed = append(changed, s.Name)
			}
		}
	}
	var removed []string
	for _, s := range old {
		if !seen[s.Name] {
			removed = append(removed, s.Name)
		}
	}
	var parts []string
	for _, p := range []struct {
		verb  string
		names []string
	}{{"added", added}, {"renamed", moved}, {"changed", changed}, {"paused", paused}, {"resumed", resumed}, {"removed", removed}} {
		if len(p.names) > 0 {
			parts = append(parts, p.verb+" "+strings.Join(p.names, ", "))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "Sources: " + strings.Join(parts, "; ")
}

func diffThresholds(old, cur config.Thresholds) string {
	ob, _ := json.Marshal(old)
	nb, _ := json.Marshal(cur)
	var om, nm map[string]float64
	json.Unmarshal(ob, &om)
	json.Unmarshal(nb, &nm)
	var parts []string
	keys := make([]string, 0, len(nm))
	for k := range nm {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if nm[k] != om[k] && nm[k] != 0 {
			parts = append(parts, fmt.Sprintf("%s %g→%g", k, om[k], nm[k]))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "Thresholds: " + strings.Join(parts, ", ")
}

// perfSourceIn cleans the screen's telemetry setting: "poll" is the default
// (stored empty), overrides without an array or a mode are dropped.
func perfSourceIn(in SourceSetting) (string, map[string]string) {
	mode := strings.ToLower(strings.TrimSpace(in.PerfSource))
	if mode == config.PerfPoll {
		mode = ""
	}
	var over map[string]string
	for a, m := range in.PerfSourceArrays {
		a, m = strings.TrimSpace(a), strings.ToLower(strings.TrimSpace(m))
		if a == "" || m == "" {
			continue
		}
		if over == nil {
			over = map[string]string{}
		}
		over[a] = m
	}
	return mode, over
}

// parseVSANFabrics reads "10=A 20=B" (commas, spaces or semicolons between,
// ":" also allowed) into VSAN -> fabric. Empty gives nil (detected).
func parseVSANFabrics(text string) (map[int]string, error) {
	f := strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n' })
	if len(f) == 0 {
		return nil, nil
	}
	out := map[int]string{}
	for _, x := range f {
		v, l, ok := strings.Cut(x, "=")
		if !ok {
			v, l, ok = strings.Cut(x, ":")
		}
		n, err := strconv.Atoi(strings.TrimSpace(v))
		l = strings.ToUpper(strings.TrimSpace(l))
		if !ok || err != nil || n < 1 || n > 4094 || l != "A" && l != "B" {
			return nil, fmt.Errorf("%q: write VSAN=fabric, like 10=A 20=B", x)
		}
		out[n] = l
	}
	return out, nil
}

func formatVSANFabrics(m map[int]string) string {
	vs := make([]int, 0, len(m))
	for v := range m {
		vs = append(vs, v)
	}
	sort.Ints(vs)
	parts := make([]string, len(vs))
	for i, v := range vs {
		parts[i] = fmt.Sprintf("%d=%s", v, m[v])
	}
	return strings.Join(parts, " ")
}
