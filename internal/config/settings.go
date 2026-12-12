package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Thresholds decide what SANset calls slow or busy. Zero fields take the
// defaults below, so an empty block keeps the built-in behaviour.
type Thresholds struct {
	SlowMs      float64 `yaml:"slow_ms,omitempty" json:"slow_ms"`             // write latency floor for "slow", ms (5)
	SlowRatio   float64 `yaml:"slow_ratio,omitempty" json:"slow_ratio"`       // and at least this many times its 4-week normal (2)
	PortWarn    float64 `yaml:"port_warn,omitempty" json:"port_warn"`         // MDS port, % of line rate (70)
	PortBad     float64 `yaml:"port_bad,omitempty" json:"port_bad"`           // (90)
	TxWaitWarn  float64 `yaml:"txwait_warn,omitempty" json:"txwait_warn"`     // % of time at zero Tx credits (1)
	TxWaitBad   float64 `yaml:"txwait_bad,omitempty" json:"txwait_bad"`       // (10)
	FEBusyWarn  float64 `yaml:"fe_busy_warn,omitempty" json:"fe_busy_warn"`   // PowerMax FE port % busy (50)
	FEBusyBad   float64 `yaml:"fe_busy_bad,omitempty" json:"fe_busy_bad"`     // (70)
	DirBusyWarn float64 `yaml:"dir_busy_warn,omitempty" json:"dir_busy_warn"` // PowerMax FE director % busy (60)
	DirBusyBad  float64 `yaml:"dir_busy_bad,omitempty" json:"dir_busy_bad"`   // (80)
	QueueWarn   float64 `yaml:"queue_warn,omitempty" json:"queue_warn"`       // FE director queue depth use, % (50)
	QueueBad    float64 `yaml:"queue_bad,omitempty" json:"queue_bad"`         // (80)
	IOLimitWarn float64 `yaml:"io_limit_warn,omitempty" json:"io_limit_warn"` // % of time over the host I/O limit (5)
	IOLimitBad  float64 `yaml:"io_limit_bad,omitempty" json:"io_limit_bad"`   // (25)
	IOPSJump    float64 `yaml:"iops_jump,omitempty" json:"iops_jump"`         // IOPS this many times normal = workload grew (1.8)
	// Seasonal anomalies (docs/anomaly.md): off normal when the score (a
	// Z-score against the normal for this hour of the week) passes AnomalyZ
	// and the latency is at least SlowMs. LearnDays of history before an
	// object has a normal; under 7 the normal is per hour of the day (labs, sansim).
	AnomalyZ  float64 `yaml:"anomaly_z,omitempty" json:"anomaly_z"`   // (3)
	LearnDays float64 `yaml:"learn_days,omitempty" json:"learn_days"` // (14)
	// Capacity surge (docs/capacity-surge.md): a pool that grew at least
	// SurgeTB terabytes or SurgePct % of its size in 3 hours, and 4x its usual growth.
	SurgeTB  float64 `yaml:"surge_tb,omitempty" json:"surge_tb"`   // (5)
	SurgePct float64 `yaml:"surge_pct,omitempty" json:"surge_pct"` // (3)
	// PVC fullness (from each OpenShift cluster's Prometheus): full at
	// PVCFullPct; "barely used" under PVCEmptyPct when at least PVCEmptyGiB big.
	PVCFullPct  float64 `yaml:"pvc_full_pct,omitempty" json:"pvc_full_pct"`   // (90)
	PVCEmptyPct float64 `yaml:"pvc_empty_pct,omitempty" json:"pvc_empty_pct"` // (5)
	PVCEmptyGiB float64 `yaml:"pvc_empty_gib,omitempty" json:"pvc_empty_gib"` // (200)
}

// OpticDropDB is how far an SFP's Rx power may fall below its own 7-day
// median before it is called "dropping" (a clean link varies by a few tenths).
const OpticDropDB = 1.5

// DefaultThresholds are the built-in limits (docs/diagnosis.md explains each).
var DefaultThresholds = Thresholds{
	SlowMs: 5, SlowRatio: 2,
	PortWarn: 70, PortBad: 90, TxWaitWarn: 1, TxWaitBad: 10,
	FEBusyWarn: 50, FEBusyBad: 70, DirBusyWarn: 60, DirBusyBad: 80,
	QueueWarn: 50, QueueBad: 80, IOLimitWarn: 5, IOLimitBad: 25, IOPSJump: 1.8,
	AnomalyZ: 3, LearnDays: 14, SurgeTB: 5, SurgePct: 3, PVCFullPct: 90, PVCEmptyPct: 5, PVCEmptyGiB: 200,
}

func (t *Thresholds) applyDefaults() {
	d := DefaultThresholds
	for _, p := range []struct {
		v *float64
		d float64
	}{
		{&t.SlowMs, d.SlowMs}, {&t.SlowRatio, d.SlowRatio}, {&t.PortWarn, d.PortWarn}, {&t.PortBad, d.PortBad},
		{&t.TxWaitWarn, d.TxWaitWarn}, {&t.TxWaitBad, d.TxWaitBad}, {&t.FEBusyWarn, d.FEBusyWarn}, {&t.FEBusyBad, d.FEBusyBad},
		{&t.DirBusyWarn, d.DirBusyWarn}, {&t.DirBusyBad, d.DirBusyBad}, {&t.QueueWarn, d.QueueWarn}, {&t.QueueBad, d.QueueBad},
		{&t.IOLimitWarn, d.IOLimitWarn}, {&t.IOLimitBad, d.IOLimitBad}, {&t.IOPSJump, d.IOPSJump},
		{&t.AnomalyZ, d.AnomalyZ}, {&t.LearnDays, d.LearnDays}, {&t.SurgeTB, d.SurgeTB}, {&t.SurgePct, d.SurgePct},
		{&t.PVCFullPct, d.PVCFullPct}, {&t.PVCEmptyPct, d.PVCEmptyPct}, {&t.PVCEmptyGiB, d.PVCEmptyGiB},
	} {
		if *p.v == 0 {
			*p.v = p.d
		}
	}
}

func (t Thresholds) validate() []error {
	var errs []error
	pct := func(name string, warn, bad float64) {
		if warn < 0 || bad > 100 || warn >= bad {
			errs = append(errs, fmt.Errorf("api.thresholds: %s: warning must be below bad, both between 0 and 100", name))
		}
	}
	if t.SlowMs < 0.1 || t.SlowMs > 1000 {
		errs = append(errs, errors.New("api.thresholds: slow_ms must be between 0.1 and 1000"))
	}
	if t.SlowRatio < 1 || t.SlowRatio > 100 {
		errs = append(errs, errors.New("api.thresholds: slow_ratio must be between 1 and 100"))
	}
	if t.IOPSJump < 1 || t.IOPSJump > 100 {
		errs = append(errs, errors.New("api.thresholds: iops_jump must be between 1 and 100"))
	}
	for _, r := range []struct {
		name      string
		v, lo, hi float64
	}{
		{"anomaly_z", t.AnomalyZ, 1, 20}, {"learn_days", t.LearnDays, 1, 90}, {"surge_tb", t.SurgeTB, 0.1, 1000},
		{"surge_pct", t.SurgePct, 0.1, 100}, {"pvc_full_pct", t.PVCFullPct, 50, 100}, {"pvc_empty_pct", t.PVCEmptyPct, 0.1, 50},
		{"pvc_empty_gib", t.PVCEmptyGiB, 1, 100000},
	} {
		if r.v < r.lo || r.v > r.hi {
			errs = append(errs, fmt.Errorf("api.thresholds: %s must be between %g and %g", r.name, r.lo, r.hi))
		}
	}
	pct("port", t.PortWarn, t.PortBad)
	pct("txwait", t.TxWaitWarn, t.TxWaitBad)
	pct("fe_busy", t.FEBusyWarn, t.FEBusyBad)
	pct("dir_busy", t.DirBusyWarn, t.DirBusyBad)
	pct("queue", t.QueueWarn, t.QueueBad)
	pct("io_limit", t.IOLimitWarn, t.IOLimitBad)
	return errs
}

// Settings configures the Settings screen. Changes made there go to a small
// overlay file (a ConfigMap in Kubernetes) that every SANset pod reads on top
// of config.yaml. Only SANset's own settings can change; sources are never
// written to.
type Settings struct {
	// File is the overlay as the pods see it (the mounted ConfigMap).
	// Default /etc/sanset/settings/settings.yaml; a missing file is no overlay.
	File string `yaml:"file"`
	// ConfigMap is where the api saves changes in Kubernetes (the chart sets
	// it, with a Role that may update only this ConfigMap). Empty: the api
	// writes File directly (one-node or dev setups).
	ConfigMap string `yaml:"configmap"`
	Namespace string `yaml:"namespace"` // default: the pod's own namespace
	// Editors: "admins" (default: members of api.auth.admin_group), "everyone"
	// (anyone who can open the UI; for labs without sign-in) or "nobody".
	Editors string `yaml:"editors"`
	// SecretsDir: a source's password_file and ca_file set in the UI must be
	// under it (or already used in config.yaml). Default /etc/sanset/secrets.
	SecretsDir string `yaml:"secrets_dir"`
}

// Settings editor modes.
const (
	EditorsAdmins   = "admins"
	EditorsEveryone = "everyone"
	EditorsNobody   = "nobody"
)

// CADir is where the chart mounts CA certificates.
const CADir = "/etc/sanset/ca"

const defaultSettingsFile = "/etc/sanset/settings/settings.yaml"

func (s *Settings) applyDefaults() {
	if s.File == "" {
		s.File = defaultSettingsFile
	}
	if s.Editors == "" {
		s.Editors = EditorsAdmins
	}
	if s.SecretsDir == "" {
		s.SecretsDir = "/etc/sanset/secrets"
	}
}

// Overlay is what the Settings screen changes. A section that is present
// replaces the same section of config.yaml; an absent one leaves it alone.
type Overlay struct {
	Sources *[]Source `yaml:"sources,omitempty" json:"sources,omitempty"`
	// SourcesBase / SourcesKnown: config.yaml's sources when Sources was
	// saved (settings_sources.go).
	SourcesBase  map[string]string `yaml:"sources_base,omitempty" json:"sources_base,omitempty"`
	SourcesKnown []string          `yaml:"sources_known,omitempty" json:"sources_known,omitempty"`
	Owners       *[]OwnerRule      `yaml:"owners,omitempty" json:"owners,omitempty"`
	Checks       *[]CheckIgnore    `yaml:"checks,omitempty" json:"checks,omitempty"`
	// Triage: finding and root cause state and maintenance windows
	// (docs/triage.md); written by POST /api/triage, not the Settings tabs.
	Triage     *Triage       `yaml:"triage,omitempty" json:"triage,omitempty"`
	Expiries   *[]Expiry     `yaml:"expiries,omitempty" json:"expiries,omitempty"`
	Golden     *[]GoldenRule `yaml:"golden,omitempty" json:"golden,omitempty"`
	Apps       *Apps         `yaml:"apps,omitempty" json:"apps,omitempty"`
	Thresholds *Thresholds   `yaml:"thresholds,omitempty" json:"thresholds,omitempty"`
	AI         *AIOverlay    `yaml:"ai,omitempty" json:"ai,omitempty"`
	Auth       *AuthOverlay  `yaml:"auth,omitempty" json:"auth,omitempty"`
	// Metrics replaces config.yaml's metrics section: external
	// VictoriaMetrics and Harvest, applied live.
	Metrics *MetricsLive `yaml:"metrics,omitempty" json:"metrics,omitempty"`
	// Brain replaces config.yaml's brain section, except token_file (the
	// token itself lives in a Secret, never here).
	Brain *Brain `yaml:"brain,omitempty" json:"brain,omitempty"`
	// LegacyPlan is the old helm plan (metrics_db). Read so old overlays
	// still parse; ignored, and dropped on the next metrics save.
	LegacyPlan *MetricsDB `yaml:"metrics_db,omitempty" json:"-"`
	History    []Change   `yaml:"history,omitempty" json:"history,omitempty"`
	// Sites replaces config.yaml's sites list (docs/sites.md).
	Sites *[]Site `yaml:"sites,omitempty" json:"sites,omitempty"`
	// NetAppExclude replaces config.yaml's netapp_exclude list.
	NetAppExclude *[]NetAppExclude `yaml:"netapp_exclude,omitempty" json:"netapp_exclude,omitempty"`
	// Tuner: the rule tuner's accepted and rejected proposals (docs/rule-tuner.md);
	// written by POST /api/tuner/*, not the Settings tabs.
	Tuner *[]TunerDecision `yaml:"tuner,omitempty" json:"tuner,omitempty"`
	// GameLab: lab mode on/off and the auto-undo time (Settings > Game lab).
	// The lab systems and their accounts stay in config.yaml only.
	GameLab *GameLabOverlay `yaml:"game_lab,omitempty" json:"game_lab,omitempty"`
	// Ticket: the ticket title and body templates (Settings > Tickets).
	Ticket *Ticket `yaml:"ticket,omitempty" json:"ticket,omitempty"`
	// DefChangeDismissed: "definition changed" markers an admin said were real
	// (docs/definition-changes.md); written by POST /api/defchanges/dismiss.
	DefChangeDismissed *[]DefDismissal `yaml:"defchange_dismissed,omitempty" json:"defchange_dismissed,omitempty"`
}

// AIOverlay is the part of api.ai the UI may change. The key and CA files
// stay as config.yaml has them, so the UI cannot point the key elsewhere.
type AIOverlay struct {
	BaseURL   string `yaml:"base_url" json:"base_url"`
	Model     string `yaml:"model" json:"model"`
	KeyHeader string `yaml:"key_header" json:"key_header"`
	// Insecure: https:// gateway without a certificate check (no CA file).
	Insecure bool `yaml:"insecure_skip_verify,omitempty" json:"insecure_skip_verify"`
	// Off: no model call anywhere; Disabled: features that make none.
	Off      bool     `yaml:"off,omitempty" json:"off"`
	Disabled []string `yaml:"disabled_features,omitempty" json:"disabled_features"`
	// AI on duty (docs/ai-duty.md): daily cap, what the model may look at,
	// and the background AI.
	TokensPerDay int           `yaml:"tokens_per_day,omitempty" json:"tokens_per_day"`
	DeniedTools  []string      `yaml:"denied_tools,omitempty" json:"denied_tools"`
	Background   *AIBackground `yaml:"background,omitempty" json:"background,omitempty"`
}

// AuthOverlay is the part of api.auth the UI may change. The session key
// and session length stay as config.yaml has them. No password is kept:
// SANset binds as the person signing in.
type AuthOverlay struct {
	LDAPURLs   []string `yaml:"ldap_urls" json:"ldap_urls"`
	Domain     string   `yaml:"domain" json:"domain"`
	Group      string   `yaml:"group" json:"group"`
	AdminGroup string   `yaml:"admin_group" json:"admin_group"`
	// Groups and AdminGroups are the groups after the first (old api
	// versions read only group and admin_group).
	Groups      []string `yaml:"groups,omitempty" json:"groups"`
	AdminGroups []string `yaml:"admin_groups,omitempty" json:"admin_groups"`
	BaseDN      string   `yaml:"base_dn,omitempty" json:"base_dn"`
	NetBIOS     string   `yaml:"netbios_domain,omitempty" json:"netbios_domain"`
	StartTLS    bool     `yaml:"start_tls,omitempty" json:"start_tls"`
	CAFile      string   `yaml:"ca_file,omitempty" json:"ca_file"`
	// Insecure: TLS without checking the DCs' certificate (no CA file).
	Insecure bool `yaml:"insecure_skip_verify,omitempty" json:"insecure_skip_verify"`
	// Plain: ldap:// without StartTLS, passwords in clear.
	Plain bool `yaml:"allow_plain_ldap,omitempty" json:"allow_plain_ldap"`
}

// Change is one saved edit, newest last.
type Change struct {
	At   time.Time `yaml:"at" json:"at"`
	User string    `yaml:"user" json:"user"`
	What string    `yaml:"what" json:"what"`
}

// MaxHistory changes are kept in the overlay.
const MaxHistory = 30

// Sections lists the overlay sections that are set.
func (o *Overlay) Sections() []string {
	out := []string{}
	if o == nil {
		return out
	}
	if o.Sources != nil {
		out = append(out, "sources")
	}
	if o.Owners != nil {
		out = append(out, "owners")
	}
	if o.Checks != nil {
		out = append(out, "checks")
	}
	if o.Triage != nil {
		out = append(out, "triage")
	}
	if o.Expiries != nil {
		out = append(out, "expiries")
	}
	if o.Golden != nil {
		out = append(out, "golden")
	}
	if o.Apps != nil {
		out = append(out, "apps")
	}
	if o.Thresholds != nil {
		out = append(out, "thresholds")
	}
	if o.AI != nil {
		out = append(out, "ai")
	}
	if o.Auth != nil {
		out = append(out, "auth")
	}
	if o.Metrics != nil {
		out = append(out, "metrics")
	}
	if o.Brain != nil {
		out = append(out, "brain")
	}
	if o.Sites != nil {
		out = append(out, "sites")
	}
	if o.NetAppExclude != nil {
		out = append(out, "netapp_exclude")
	}
	if o.Tuner != nil {
		out = append(out, "tuner")
	}
	if o.GameLab != nil {
		out = append(out, "game_lab")
	}
	if o.Ticket != nil {
		out = append(out, "ticket")
	}
	if o.DefChangeDismissed != nil {
		out = append(out, "defchange_dismissed")
	}
	return out
}

// State is a loaded config with where each part came from.
type State struct {
	Base    *Config  // config.yaml as written, no defaults
	Overlay *Overlay // the Settings overlay; empty when there is none
	Raw     *Config  // Base with Overlay applied, no defaults (what the UI edits)
	Bytes   []byte   // config.yaml and overlay bytes, to notice changes
}

// ParseOverlay reads an overlay; unknown keys are errors.
func ParseOverlay(b []byte) (*Overlay, error) {
	var o Overlay
	if len(bytes.TrimSpace(b)) == 0 {
		return &o, nil
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&o); err != nil {
		if errors.Is(err, io.EOF) {
			// Only comments or "---" (the chart's first, empty overlay): nothing set yet.
			return &Overlay{}, nil
		}
		return nil, fmt.Errorf("settings overlay: %w", err)
	}
	return &o, nil
}

// MarshalOverlay writes an overlay as YAML.
func MarshalOverlay(o *Overlay) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString("# Written by the SANset Settings screen. Sections here replace the same sections of config.yaml.\n")
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(o); err != nil {
		return nil, err
	}
	return buf.Bytes(), enc.Close()
}

func parseRaw(b []byte) (*Config, error) {
	var c Config
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	return &c, nil
}

// SettingsFile is where the overlay of a raw config is read from.
func SettingsFile(raw *Config) string {
	if raw.API.Settings.File != "" {
		return raw.API.Settings.File
	}
	return defaultSettingsFile
}

// Apply returns base with the overlay's sections in place (a deep enough
// copy: base is not changed).
func (o *Overlay) Apply(base *Config) *Config {
	c := *base
	c.Sources = append([]Source(nil), base.Sources...)
	c.Sites = append([]Site(nil), base.Sites...)
	c.API.Owners = append([]OwnerRule(nil), base.API.Owners...)
	c.API.CheckIgnores = append([]CheckIgnore(nil), base.API.CheckIgnores...)
	c.API.GoldenRules = append([]GoldenRule(nil), base.API.GoldenRules...)
	c.API.Apps.Rules = append([]AppRule(nil), base.API.Apps.Rules...)
	c.API.Expiries = append([]Expiry(nil), base.API.Expiries...)
	c.API.Triage = base.API.Triage.clone()
	if o == nil {
		return &c
	}
	if o.Sources != nil {
		c.Sources = o.mergeSources(base.Sources)
	}
	if o.Owners != nil {
		c.API.Owners = append([]OwnerRule(nil), (*o.Owners)...)
	}
	if o.Checks != nil {
		c.API.CheckIgnores = append([]CheckIgnore(nil), (*o.Checks)...)
	}
	if o.Triage != nil {
		c.API.Triage = o.Triage.clone()
	}
	if o.Expiries != nil {
		c.API.Expiries = append([]Expiry(nil), (*o.Expiries)...)
	}
	if o.Golden != nil {
		c.API.GoldenRules = append([]GoldenRule(nil), (*o.Golden)...)
	}
	if o.Apps != nil {
		c.API.Apps = Apps{Rules: append([]AppRule(nil), o.Apps.Rules...), Tags: o.Apps.Tags}
	}
	if o.Thresholds != nil {
		c.API.Thresholds = *o.Thresholds
	}
	if o.AI != nil {
		c.API.AI.BaseURL, c.API.AI.Model, c.API.AI.KeyHeader = o.AI.BaseURL, o.AI.Model, o.AI.KeyHeader
		c.API.AI.InsecureSkipVerify = o.AI.Insecure
		c.API.AI.Off, c.API.AI.DisabledFeatures = o.AI.Off, append([]string(nil), o.AI.Disabled...)
		c.API.AI.TokensPerDay, c.API.AI.DeniedTools = o.AI.TokensPerDay, append([]string(nil), o.AI.DeniedTools...)
		if o.AI.Background != nil {
			c.API.AI.Background = *o.AI.Background
		}
	}
	if a := o.Auth; a != nil {
		c.API.Auth.LDAPURLs = append([]string(nil), a.LDAPURLs...)
		c.API.Auth.Domain, c.API.Auth.Group, c.API.Auth.AdminGroup = a.Domain, a.Group, a.AdminGroup
		c.API.Auth.Groups, c.API.Auth.AdminGroups = append([]string(nil), a.Groups...), append([]string(nil), a.AdminGroups...)
		c.API.Auth.BaseDN, c.API.Auth.StartTLS, c.API.Auth.CAFile = a.BaseDN, a.StartTLS, a.CAFile
		c.API.Auth.NetBIOS = a.NetBIOS
		c.API.Auth.InsecureSkipVerify, c.API.Auth.AllowPlainLDAP = a.Insecure, a.Plain
	}
	if o.Metrics != nil {
		c.Metrics = *o.Metrics
	}
	if o.Sites != nil {
		c.Sites = append([]Site(nil), (*o.Sites)...)
	}
	if o.NetAppExclude != nil {
		c.NetAppExclude = append([]NetAppExclude(nil), (*o.NetAppExclude)...)
	}
	if o.Tuner != nil {
		c.API.Tuner.Decisions = append([]TunerDecision(nil), (*o.Tuner)...)
	}
	if o.Ticket != nil {
		c.API.Ticket = *o.Ticket
	}
	if o.GameLab != nil {
		c.GameLab.Enabled, c.GameLab.AutoUndoMinutes = o.GameLab.Enabled, o.GameLab.AutoUndoMinutes
		if o.GameLab.Systems != nil {
			c.GameLab.Systems = append([]LabSystem{}, (*o.GameLab.Systems)...)
		}
	}
	if o.DefChangeDismissed != nil {
		c.API.DefChange.Dismissed = append([]DefDismissal(nil), (*o.DefChangeDismissed)...)
	}
	if o.Brain != nil {
		b := *o.Brain
		b.TokenFile, b.Demo = base.Brain.TokenFile, base.Brain.Demo
		b.Servers = append([]BrainServer(nil), o.Brain.Servers...)
		b.Docs = append([]string(nil), o.Brain.Docs...)
		if len(o.Brain.Live) == 0 {
			b.Live = base.Brain.Live // the screen does not edit them: config.yaml's stay
		}
		c.Brain = b
	}
	return &c
}

// Effective applies defaults to a raw config (a copy) and validates it.
func Effective(raw *Config) (*Config, error) {
	c := *raw
	c.Sources = make([]Source, len(raw.Sources))
	for i, s := range raw.Sources {
		s.Aria.StatKeys = append([]string(nil), s.Aria.StatKeys...)
		s.MDS.CounterCommands = append([]string(nil), s.MDS.CounterCommands...)
		c.Sources[i] = s
	}
	c.applyDefaults()
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

// CheckOverlay refuses overlay changes the UI must not make: a source
// secret or CA outside the secrets folder (unless config.yaml already uses
// that file or variable), so a UI edit can never send another secret
// to a source.
func CheckOverlay(base *Config, o *Overlay) error {
	if o == nil {
		return nil
	}
	dir := base.API.Settings.SecretsDir
	if dir == "" {
		dir = "/etc/sanset/secrets"
	}
	if a := o.Auth; a != nil && a.CAFile != "" && a.CAFile != base.API.Auth.CAFile && !underDir(a.CAFile, dir, CADir) {
		return fmt.Errorf("auth: ca_file must be under %s or %s", dir, CADir)
	}
	if b := o.Brain; b != nil && b.CAFile != "" && b.CAFile != base.Brain.CAFile && !underDir(b.CAFile, dir, CADir) {
		return fmt.Errorf("brain: ca_file must be under %s or %s", dir, CADir)
	}
	// Files that hold SANset's own secrets: never sent to a URL set on the screen.
	own := map[string]bool{}
	for _, f := range []string{base.API.Auth.SessionKeyFile, base.API.MCP.TokensFile, base.API.AI.KeyFile, base.Brain.TokenFile,
		base.API.Incidents.WebhookTokenFile, base.API.Upgrade.TokenFile} {
		if f != "" {
			own[filepath.Clean(f)] = true
		}
	}
	var errs []error
	if m := o.Metrics; m != nil {
		// Nor a source's password or token: "Test connection" would send
		// a Unisphere or vCenter password to the URL typed on the screen.
		srcSecret := map[string]string{}
		srcs := base.Sources
		if o.Sources != nil {
			srcs = append(slices.Clone(srcs), *o.Sources...)
		}
		for _, s := range srcs {
			for _, f := range []string{s.PasswordFile, s.TokenFile} {
				if f != "" {
					srcSecret[filepath.Clean(f)] = s.Name
				}
			}
		}
		for _, k := range []struct{ what, key string }{
			{"password_key", m.PasswordKey}, {"bearer_token_key", m.BearerTokenKey},
			{"harvest password_key", m.Harvest.PasswordKey}, {"harvest bearer_token_key", m.Harvest.BearerTokenKey},
		} {
			if n, ok := srcSecret[filepath.Join(dir, filepath.Base(k.key))]; k.key != "" && ok {
				errs = append(errs, fmt.Errorf("metrics: %s %s is source %s's password or token", k.what, k.key, n))
			}
		}
		for _, k := range []struct{ what, key string }{
			{"password_key", m.PasswordKey}, {"bearer_token_key", m.BearerTokenKey},
			{"harvest password_key", m.Harvest.PasswordKey}, {"harvest bearer_token_key", m.Harvest.BearerTokenKey},
		} {
			if k.key != "" && own[filepath.Join(dir, filepath.Base(k.key))] {
				errs = append(errs, fmt.Errorf("metrics: %s %s holds a SANset secret (session key, MCP tokens, AI key, brain, webhook or upgrade token)", k.what, k.key))
			}
		}
	}
	errs = append(errs, checkGameLabFiles(base, o.GameLab, dir, own)...) // Settings > Game lab (gamelab.go)
	if o.Sources == nil {
		return errors.Join(errs...)
	}
	files, envs := map[string]bool{}, map[string]bool{}
	for _, s := range base.Sources {
		files[s.PasswordFile], files[s.CAFile], files[s.TokenFile] = true, true, true
		envs[s.PasswordEnv], envs[s.TokenEnv] = true, true
		files[s.OCP.ThanosTokenFile], files[s.OCP.ThanosCAFile] = true, true
		envs[s.OCP.ThanosTokenEnv] = true
	}
	for _, f := range []string{base.API.Metrics.PasswordFile, base.Collector.Metrics.PasswordFile} {
		if f != "" {
			own[filepath.Clean(f)] = true
		}
	}
	under := func(p string, dirs ...string) bool {
		return p == "" || files[p] || underDir(p, dirs...)
	}
	for _, s := range *o.Sources {
		// A kuparashit token is a secret sent to the source like a password.
		// The Thanos token is sent to thanos_url like a password.
		for _, f := range []struct{ what, path string }{{"password_file", s.PasswordFile}, {"token_file", s.TokenFile}, {"openshift.thanos_token_file", s.OCP.ThanosTokenFile}} {
			if f.path == "" {
				continue
			}
			if own[filepath.Clean(f.path)] {
				errs = append(errs, fmt.Errorf("source %q: %s %s holds a SANset secret, not a source password", s.Name, f.what, f.path))
			} else if !under(f.path, dir) {
				errs = append(errs, fmt.Errorf("source %q: %s must be under %s", s.Name, f.what, dir))
			}
		}
		if !under(s.CAFile, dir, CADir) {
			errs = append(errs, fmt.Errorf("source %q: ca_file must be under %s or %s", s.Name, dir, CADir))
		}
		if !under(s.OCP.ThanosCAFile, dir, CADir) {
			errs = append(errs, fmt.Errorf("source %q: openshift.thanos_ca_file must be under %s or %s", s.Name, dir, CADir))
		}
		for _, e := range []struct{ what, name string }{{"password_env", s.PasswordEnv}, {"token_env", s.TokenEnv}, {"openshift.thanos_token_env", s.OCP.ThanosTokenEnv}} {
			if e.name != "" && !envs[e.name] {
				errs = append(errs, fmt.Errorf("source %q: %s %s is not one config.yaml already uses; use a file under %s", s.Name, e.what, e.name, dir))
			}
		}
	}
	return errors.Join(errs...)
}

func underDir(p string, dirs ...string) bool {
	c := filepath.Clean(p)
	for _, d := range dirs {
		if filepath.IsAbs(c) && strings.HasPrefix(c, filepath.Clean(d)+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// LoadState reads config.yaml and the Settings overlay named in it.
func LoadState(path string) (*State, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	base, err := parseRaw(b)
	if err != nil {
		return nil, err
	}
	st := &State{Base: base, Overlay: &Overlay{}, Bytes: b}
	ob, err := os.ReadFile(SettingsFile(base))
	switch {
	case err == nil:
		o, perr := ParseOverlay(ob)
		if perr != nil {
			return nil, &overlayError{err: perr, data: ob}
		}
		st.Overlay = o
		st.Bytes = append(append(append([]byte(nil), b...), 0), ob...)
	case !errors.Is(err, os.ErrNotExist):
		return nil, fmt.Errorf("settings overlay: %w", err)
	}
	st.Raw = st.Overlay.Apply(base)
	return st, nil
}

// overlayError is an overlay file that does not parse strictly (a key from
// a newer SANset after a rollback, or a hand edit). data is kept so the
// sections that still parse can be used.
type overlayError struct {
	err  error
	data []byte
}

func (e *overlayError) Error() string { return e.err.Error() }
func (e *overlayError) Unwrap() error { return e.err }

// LoadStrict reads config.yaml and the Settings overlay like Load, but
// never falls back: an overlay that does not parse (unknown keys included) or
// does not validate on top of config.yaml is an error, and so is a
// config.yaml that does not validate on its own. overlayPath overrides the
// overlay named in config.yaml (api.settings.file); given explicitly, it must
// exist. `sanset config check` uses it before an upgrade: the new binary
// proves it can read what the running version wrote.
func LoadStrict(path, overlayPath string) (*State, *Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	base, err := parseRaw(b)
	if err != nil {
		return nil, nil, err
	}
	if _, err := Effective(base); err != nil {
		return nil, nil, fmt.Errorf("config.yaml: %w", err)
	}
	st := &State{Base: base, Overlay: &Overlay{}, Bytes: b}
	op := overlayPath
	if op == "" {
		op = SettingsFile(base)
	}
	ob, err := os.ReadFile(op)
	switch {
	case err == nil:
		o, perr := ParseOverlay(ob)
		if perr != nil {
			return nil, nil, fmt.Errorf("%s: %w", op, perr)
		}
		st.Overlay = o
		st.Bytes = append(append(append([]byte(nil), b...), 0), ob...)
	case overlayPath == "" && errors.Is(err, os.ErrNotExist):
		// No overlay yet: the Settings screen was never used.
	default:
		return nil, nil, fmt.Errorf("settings overlay: %w", err)
	}
	st.Raw = st.Overlay.Apply(base)
	c, err := Effective(st.Raw)
	if err != nil {
		return nil, nil, fmt.Errorf("config.yaml with the settings overlay %s: %w", op, err)
	}
	return st, c, nil
}

// Load reads config.yaml with the Settings overlay applied, with defaults,
// validated. A bad overlay never stops a pod: it starts from config.yaml with
// every overlay section that still validates on its own. Sign-in set on the
// Settings screen is kept whenever it validates, so a pod never comes up
// open because another section went bad (a new check after an upgrade, or
// an unknown key after a rollback).
func Load(path string) (*Config, error) {
	st, err := LoadState(path)
	var oe *overlayError
	if errors.As(err, &oe) {
		b, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil, err
		}
		base, perr := parseRaw(b)
		if perr != nil {
			return nil, perr
		}
		if _, berr := Effective(base); berr != nil {
			return nil, berr
		}
		slog.Error("settings overlay unreadable, starting from config.yaml and the sections that still read", "err", err)
		return salvage(base, lenientOverlay(oe.data)), nil
	}
	if err != nil {
		return nil, err
	}
	c, err := Effective(st.Raw)
	if err != nil && len(st.Overlay.Sections()) > 0 {
		if _, berr := Effective(st.Base); berr == nil {
			slog.Error("settings overlay does not validate, starting from config.yaml and the sections that still validate", "err", err)
			return salvage(st.Base, st.Overlay), nil
		}
	}
	return c, err
}

// lenientOverlay reads what it can of an overlay that does not parse
// strictly: unknown keys are skipped, and a section of the wrong shape is
// left out.
func lenientOverlay(b []byte) *Overlay {
	var parts map[string]yaml.Node
	if yaml.Unmarshal(b, &parts) != nil {
		return &Overlay{}
	}
	o := &Overlay{}
	for k, n := range parts {
		one, err := yaml.Marshal(map[string]*yaml.Node{k: &n})
		if err != nil {
			continue
		}
		var x Overlay
		if yaml.Unmarshal(one, &x) != nil {
			continue
		}
		switch k {
		case "sources":
			o.Sources = x.Sources
		case "owners":
			o.Owners = x.Owners
		case "checks":
			o.Checks = x.Checks
		case "triage":
			o.Triage = x.Triage
		case "expiries":
			o.Expiries = x.Expiries
		case "golden":
			o.Golden = x.Golden
		case "apps":
			o.Apps = x.Apps
		case "thresholds":
			o.Thresholds = x.Thresholds
		case "ai":
			o.AI = x.AI
		case "auth":
			o.Auth = x.Auth
		case "metrics":
			o.Metrics = x.Metrics
		case "brain":
			o.Brain = x.Brain
		case "sites":
			o.Sites = x.Sites
		case "netapp_exclude":
			o.NetAppExclude = x.NetAppExclude
		case "tuner":
			o.Tuner = x.Tuner
		case "game_lab":
			o.GameLab = x.GameLab
		case "ticket":
			o.Ticket = x.Ticket
		case "defchange_dismissed":
			o.DefChangeDismissed = x.DefChangeDismissed
		}
	}
	return o
}

// salvage applies the overlay's sections one at a time, sign-in first, and
// keeps each that still validates. base must validate on its own.
func salvage(base *Config, o *Overlay) *Config {
	keep := &Overlay{}
	try := func(name string, set func(*Overlay), present bool) {
		if !present {
			return
		}
		cand := *keep
		set(&cand)
		if _, err := Effective(cand.Apply(base)); err != nil {
			slog.Error("settings overlay: section left out, config.yaml's is used", "section", name, "err", err)
			return
		}
		*keep = cand
	}
	try("auth", func(x *Overlay) { x.Auth = o.Auth }, o.Auth != nil)
	try("sources", func(x *Overlay) { x.Sources = o.Sources }, o.Sources != nil)
	try("owners", func(x *Overlay) { x.Owners = o.Owners }, o.Owners != nil)
	try("checks", func(x *Overlay) { x.Checks = o.Checks }, o.Checks != nil)
	try("triage", func(x *Overlay) { x.Triage = o.Triage }, o.Triage != nil)
	try("expiries", func(x *Overlay) { x.Expiries = o.Expiries }, o.Expiries != nil)
	try("golden", func(x *Overlay) { x.Golden = o.Golden }, o.Golden != nil)
	try("apps", func(x *Overlay) { x.Apps = o.Apps }, o.Apps != nil)
	try("thresholds", func(x *Overlay) { x.Thresholds = o.Thresholds }, o.Thresholds != nil)
	try("ai", func(x *Overlay) { x.AI = o.AI }, o.AI != nil)
	try("metrics", func(x *Overlay) { x.Metrics = o.Metrics }, o.Metrics != nil)
	try("brain", func(x *Overlay) { x.Brain = o.Brain }, o.Brain != nil)
	try("sites", func(x *Overlay) { x.Sites = o.Sites }, o.Sites != nil)
	try("netapp_exclude", func(x *Overlay) { x.NetAppExclude = o.NetAppExclude }, o.NetAppExclude != nil)
	try("tuner", func(x *Overlay) { x.Tuner = o.Tuner }, o.Tuner != nil)
	try("game_lab", func(x *Overlay) { x.GameLab = o.GameLab }, o.GameLab != nil)
	try("ticket", func(x *Overlay) { x.Ticket = o.Ticket }, o.Ticket != nil)
	try("defchange_dismissed", func(x *Overlay) { x.DefChangeDismissed = o.DefChangeDismissed }, o.DefChangeDismissed != nil)
	c, err := Effective(keep.Apply(base))
	if err != nil { // cannot happen: each step validated
		c, _ = Effective(base)
	}
	return c
}

// Enabled is the sources that are not paused.
func Enabled(srcs []Source) []Source {
	out := make([]Source, 0, len(srcs))
	for _, s := range srcs {
		if !s.Disabled {
			out = append(out, s)
		}
	}
	return out
}
