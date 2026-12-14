// Package config loads the SANset YAML config. Credentials never live in the
// YAML itself: each source names a file (a mounted Kubernetes Secret) or an
// environment variable that holds the password.
package config

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Source types known to this build.
const (
	TypeAria      = "aria"
	TypeUnisphere = "unisphere"
	TypeMDS       = "mds"
	TypePowerFlex = "powerflex"
	TypeOCP       = "openshift"
	TypeUCS       = "ucs"
	// TypeKuparashit reads the kuparashit HTTP API (esx, vm and ds downloads
	// for all vCenters) and writes one export file per vCenter into
	// collector.kuparashit_dir for the topology job.
	TypeKuparashit = "kuparashit"
	// TypeVCenter reads a vCenter directly with a read-only user: inventory,
	// real ESXi paths and 20-second VM and host numbers (docs/vcenter.md).
	TypeVCenter = "vcenter"
	// TypeVAST reads a VAST Data cluster through its VMS REST API (any API
	// version, found on its own; internal/sources/vast, docs/vendor/vast.md).
	TypeVAST = "vast"
)

// Config is the whole file.
type Config struct {
	API       API       `yaml:"api"`
	Collector Collector `yaml:"collector"`
	Sources   []Source  `yaml:"sources"`
	// Metrics: an external VictoriaMetrics and Harvest, set on the Settings
	// screen; live for the api and the collector (MetricsLive).
	Metrics MetricsLive `yaml:"metrics"`
	// Brain: the storage team's Claude Code brain in GitLab (docs/brain.md).
	Brain Brain `yaml:"brain"`
	// Sites: the data centers, in the order pages list them (docs/sites.md).
	Sites []Site `yaml:"sites,omitempty"`
	// NetAppExclude: NetApp clusters and SVMs (from Harvest) SANset leaves
	// out everywhere (docs/netapp-exclude.md). Set on Settings > NetApp.
	NetAppExclude []NetAppExclude `yaml:"netapp_exclude,omitempty"`
	// GameLab: game days lab mode, the one place SANset may change a lab
	// system with a lab-only account (docs/gamedays.md, "Lab mode"). Off by default.
	GameLab GameLab `yaml:"game_lab,omitempty"`
}

// API configures `sanset api`.
type API struct {
	Listen       string      `yaml:"listen"`        // default :8081
	CollectorURL string      `yaml:"collector_url"` // where to fetch topology.db, e.g. http://sanset-collector:8080
	SnapshotDir  string      `yaml:"snapshot_dir"`  // local copies, default /data/api
	TopologyPath string      `yaml:"topology_path"` // instead of collector_url: serve this local file (dev)
	VMAuthURL    string      `yaml:"vmauth_url"`    // e.g. http://vmauth:8427, or an external VictoriaMetrics
	Metrics      MetricsRead `yaml:"metrics"`       // optional credentials and CA for vmauth_url
	Poll         Duration    `yaml:"poll"`          // default 30s
	Auth         Auth        `yaml:"auth"`          // sign-in; empty ldap_urls = no sign-in (dev only)
	TLS          TLS         `yaml:"tls"`           // HTTPS on listen; empty = plain HTTP
	// WarmParallel is how many of the pages' first answers the warm pass
	// (after each topology swap and every 5 minutes) loads at once. 0 = 3.
	WarmParallel int `yaml:"warm_parallel"`
	// FineReadURLs: the 20 s store's VictoriaMetrics (both copies), for the
	// VM chart's 20 s line over the last 30 days (docs/vcenter.md "20 s for
	// 30 days"). Empty: 20 s only for the last hour, read from vCenter.
	FineReadURLs []string `yaml:"fine_read_urls,omitempty"`
	// VCenterHosts: the host name each vCenter (the kuparashit name, as listed
	// in the topology) answers to in a browser, for the "Open in vCenter" links
	// (docs/sources.md). Unset: the host in the export's url, else the vCenter name.
	VCenterHosts map[string]string `yaml:"vcenter_hosts,omitempty"`
	// Owners name who owns each storage group on the Capacity page. Rules
	// are tried in order; the first whose pattern matches wins. With no rule
	// matching, the owner is whoever uses the group (vSphere cluster or
	// OpenShift namespace).
	Owners []OwnerRule `yaml:"owners"`
	// CheckIgnores hide SAN health check findings that are known and accepted
	// (a host that is single-HBA on purpose). Set from the Health checks page.
	CheckIgnores []CheckIgnore `yaml:"check_ignores"`
	// Triage: acknowledged, assigned and snoozed findings and maintenance
	// windows (docs/triage.md). Set from the pages; kept in the overlay.
	Triage Triage `yaml:"triage,omitempty"`
	// TeamStore is where triage state is kept since 2026-12 (docs/triage.md).
	TeamStore TeamStore `yaml:"team_store"`
	// Expiries: licences, support contracts and other end dates to warn
	// about (docs/expiry.md), next to the source certificates SANset sees.
	Expiries []Expiry `yaml:"expiries,omitempty"`
	// ClusterCerts: SANset's own certificates (k3s, agent, vmauth, ingress) to watch (docs/expiry.md).
	ClusterCerts ClusterCerts `yaml:"cluster_certs,omitempty"`
	// GoldenRules: config sections every MDS switch (of one fabric, or of
	// both) must have alike (docs/config-backup.md). Empty: the built-in rules.
	GoldenRules []GoldenRule `yaml:"golden_rules"`
	// Apps is no longer used (the Apps page was removed, 2026-12). Still
	// parsed, so an old config.yaml or settings overlay with apps loads.
	Apps Apps `yaml:"apps"`
	MCP  MCP  `yaml:"mcp"` // SANset as a read-only MCP server at /mcp
	AI   AI   `yaml:"ai"`  // in-app assistant through the site's model gateway
	// Events is the syslog event stream in VictoriaLogs (docs/events.md); empty url = off.
	Events Events `yaml:"events"`
	// MetricsDB is the metrics database as deployed (the chart writes it, for
	// the Settings screen; SANset reads through vmauth_url and metrics).
	MetricsDB MetricsDB `yaml:"metrics_db"`
	// Thresholds decide what is slow or busy. Empty fields take the defaults.
	Thresholds Thresholds `yaml:"thresholds"`
	// StaleAfter overrides, per source type, how old a source's newest
	// numbers may be before pages mark them stale (docs/freshness.md),
	// e.g. {unisphere: 10m, aria: 15m}.
	StaleAfter map[string]Duration `yaml:"stale_after,omitempty"`
	// Settings is the Settings screen: who may change SANset's own config
	// from the UI and where the changes are kept (never a source system).
	Settings Settings `yaml:"settings"`
	// Upgrade is the upload and status of upgrades on Settings > System.
	Upgrade Upgrade `yaml:"upgrade"`
	// Advisories is the signed advisory and end-of-support pack (docs/advisories.md).
	Advisories Advisories `yaml:"advisories"`
	// Interop is the offline interop (HCL) pack and imports (docs/interop.md).
	Interop Interop `yaml:"interop"`
	// Incidents groups problems into incidents (docs/incidents.md).
	Incidents Incidents `yaml:"incidents"`
	// Memory keeps past incidents, notes on objects and runbook drafts (docs/memory.md).
	Memory Memory `yaml:"memory"`
	// Investigations is the investigation agent (docs/investigations.md).
	Investigations Investigations `yaml:"investigations"`
	// Tuner proposes threshold changes from the team's verdicts (docs/rule-tuner.md).
	Tuner Tuner `yaml:"tuner"`
	// DefChange marks source upgrades that change how a number is computed (docs/definition-changes.md).
	DefChange DefChange `yaml:"defchange"`
	// OpticsForecast tunes the optics trend forecast (docs/optics.md, Forecast).
	OpticsForecast OpticsForecast `yaml:"optics_forecast"`
	// Decommission tunes the array decommission check (docs/decommission.md).
	Decommission Decommission `yaml:"decommission"`
	// SlowDrain tunes the slow-drain protection coverage (docs/slow-drain-protection.md).
	SlowDrain SlowDrainCfg `yaml:"slow_drain"`
	// Ticket: how "Copy as ticket" words incidents, checks and verdicts (ticket.go, docs/tickets.md).
	Ticket Ticket `yaml:"ticket,omitempty"`
}

// Memory is where the incident memory is kept (records, notes, audit).
type Memory struct {
	Disabled bool `yaml:"disabled"` // true: no records, notes or Seen before
	// ConfigMap shared by the api replicas (the chart sets it); empty: File.
	ConfigMap string `yaml:"configmap"`
	Namespace string `yaml:"namespace"` // default: the pod's own namespace
	File      string `yaml:"file"`      // default <snapshot_dir>/memory.state
}

// Investigations is the investigation agent: saved next to the incident
// history (the same ConfigMap, key "investigations", or a file).
type Investigations struct {
	Disabled bool   `yaml:"disabled"`
	File     string `yaml:"file"` // without the incidents ConfigMap; default <snapshot_dir>/investigations.state
	// DailyAt "07:00" (site time) investigates the top open incidents each
	// day; empty: off. DailyTop is how many (default 3).
	DailyAt  string `yaml:"daily_at"`
	DailyTop int    `yaml:"daily_top"`
}

// Incidents is where incident history is kept and the Grafana webhook token.
type Incidents struct {
	Disabled bool `yaml:"disabled"` // true: no incidents page, series or webhook
	// ConfigMap keeps the history, shared by the api replicas (the chart
	// sets it, with a Role that may update only this ConfigMap). Empty:
	// File is written directly (one api replica or dev).
	ConfigMap string `yaml:"configmap"`
	Namespace string `yaml:"namespace"` // default: the pod's own namespace
	File      string `yaml:"file"`      // default <snapshot_dir>/incidents.state
	// WebhookTokenFile holds the token(s) Grafana's webhook contact point
	// sends (one per line, a mounted Secret). Empty: the webhook is off.
	WebhookTokenFile string `yaml:"webhook_token_file"`
}

// Events points SANset at a VictoriaLogs that receives syslog from ESXi,
// MDS, UCS and PowerFlex (or a copy from the SIEM). SANset only queries it
// (LogsQL over HTTP), with bounded reads.
type Events struct {
	URL         string `yaml:"url"` // e.g. http://sanset-victorialogs:9428; empty = events off
	MetricsRead `yaml:",inline"`
	MaxLines    int `yaml:"max_lines"` // lines one read brings back; default 20000
}

// MCP serves SANset's read-only tools to AI clients (the Claude Code brain)
// at /mcp, with a bearer token per client.
type MCP struct {
	TokensFile string `yaml:"tokens_file"` // mounted Secret: "<client-name> <token>" per line; empty = /mcp off
	PerClient  int    `yaml:"per_client"`  // calls one client may run at once; default 4
}

// AI points the in-app assistant (Ask SANset) at an Anthropic Messages API
// endpoint on site, e.g. the gateway the Claude Code brain uses. Empty
// base_url: no model; Ask still gives SANset's own answers. key_file is
// optional: a gateway that takes no key gets requests with no key header.
type AI struct {
	BaseURL   string `yaml:"base_url"`   // e.g. https://ai-gateway.corp.local (the same as the brain's ANTHROPIC_BASE_URL)
	KeyFile   string `yaml:"key_file"`   // mounted Secret holding the key
	KeyHeader string `yaml:"key_header"` // x-api-key (default) or bearer
	Model     string `yaml:"model"`      // default claude-opus-5-5; use the name your gateway knows
	CAFile    string `yaml:"ca_file"`    // CA of the gateway's certificate
	// InsecureSkipVerify: an https:// gateway with no CA file (lab only).
	InsecureSkipVerify bool `yaml:"insecure_skip_verify"`
	// Off switches every model call off: SANset gives its own answers
	// everywhere, as with no gateway (Settings, AI gateway: AI off).
	Off bool `yaml:"off"`
	// DisabledFeatures turns single features off: ask, ask_tables,
	// change_plan, alert_drafts, incident_titles (docs/ai-guardrails.md).
	DisabledFeatures []string `yaml:"disabled_features"`
	// TokensPerDay caps the model tokens (in + out) each API pod spends in a
	// site day, every feature together; 0 = no cap (docs/ai-duty.md).
	TokensPerDay int `yaml:"tokens_per_day"`
	// DeniedTools are the tools the model may not call, by name or group
	// (configs, brain, live, metrics, people): what the AI may look at.
	DeniedTools []string `yaml:"denied_tools"`
	// Background is the AI that works with nobody asking (docs/ai-duty.md).
	Background AIBackground `yaml:"background"`
}

// AIBackground is AI on duty: what the model does in the background.
type AIBackground struct {
	Off   bool   `yaml:"off" json:"off"`     // no background model calls at all
	Model string `yaml:"model" json:"model"` // e.g. a cheaper model; "" = api.ai.model
	// TokensPerDay: background tokens in a site day (default 400000; -1 = no cap).
	TokensPerDay int `yaml:"tokens_per_day" json:"tokens_per_day"`
	// Investigate: new incidents at this severity or worse get an
	// investigation within minutes: crit (default), warn, or off.
	Investigate string `yaml:"investigate" json:"investigate"`
	PerHour     int    `yaml:"per_hour" json:"per_hour"` // auto investigations an hour (default 3)
	// Hours "07:00-19:00" (site time): background calls only then; "" = always.
	Hours string `yaml:"hours" json:"hours"`
}

// OwnerRule turns a name into an owner, e.g. match '^SG_([A-Z0-9]+)_' owner '$1'.
// GoldenRule says every switch in scope must have the same lines under the
// top-level running-config lines that start with Match (and their sub-lines).
type GoldenRule struct {
	Name   string `yaml:"name" json:"name"`
	Match  string `yaml:"match" json:"match"`                       // e.g. "feature ", "port-monitor", "ntp server"
	Fabric string `yaml:"fabric,omitempty" json:"fabric,omitempty"` // "A", "B" or "" (both fabrics)
}

// CheckIgnore hides the findings of one check whose object matches.
type CheckIgnore struct {
	Check  string `yaml:"check" json:"check"`   // check id, e.g. host_single_hba
	Object string `yaml:"object" json:"object"` // the finding's object; * matches any run of characters
	Reason string `yaml:"reason" json:"reason"` // why it is accepted (required)
	By     string `yaml:"by,omitempty" json:"by,omitempty"`
	At     string `yaml:"at,omitempty" json:"at,omitempty"`
}

type OwnerRule struct {
	Match string `yaml:"match"` // Go regular expression
	On    string `yaml:"on"`    // what it is matched against: group (default), cluster (vSphere or OpenShift) or namespace
	Owner string `yaml:"owner"` // template with $1, ${name}; default $1, or the whole match without a group
}

// MetricsRead holds optional read credentials for a VictoriaMetrics the site
// already runs (vmauth_url pointing outside the chart), or the bundled
// vmauth's token (the chart sets bearer_token_file, docs/grafana.md).
type MetricsRead struct {
	Username        string `yaml:"username"`          // basic auth
	PasswordFile    string `yaml:"password_file"`     // e.g. /etc/sanset/secrets/vm-read
	BearerTokenFile string `yaml:"bearer_token_file"` // instead of basic auth: Authorization: Bearer <file content>
	CAFile          string `yaml:"ca_file"`           // for an https:// URL with an internal CA
	// InsecureSkipVerify skips the certificate check (lab only; off by default).
	InsecureSkipVerify bool `yaml:"insecure_skip_verify"`
}

// UsesTLS says whether any LDAP URL connects with TLS (ldaps://, or ldap:// with StartTLS).
func (a Auth) UsesTLS() bool {
	for _, u := range append(append([]string(nil), a.LDAPURLs...), a.GCURLs...) {
		if strings.HasPrefix(u, "ldaps://") || a.StartTLS {
			return true
		}
	}
	return false
}

// AllowedGroups is group then groups, trimmed, blanks and repeats dropped
// (case is ignored, as AD does).
func (a Auth) AllowedGroups() []string { return GroupList(a.Group, a.Groups) }

// AdminGroupList is admin_group then admin_groups, like AllowedGroups.
func (a Auth) AdminGroupList() []string { return GroupList(a.AdminGroup, a.AdminGroups) }

// GroupList joins one group and a list of groups: trimmed, no blanks, no
// repeats (case ignored).
func GroupList(first string, more []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, g := range append([]string{first}, more...) {
		g = strings.TrimSpace(g)
		if k := strings.ToLower(g); g != "" && !seen[k] {
			seen[k] = true
			out = append(out, g)
		}
	}
	return out
}

// Auth is sign-in with an Active Directory username and password. SANset
// binds to AD as the user (user@domain) and lets them in only if they are a
// member, directly or through nested groups, of Group or any of Groups.
type Auth struct {
	LDAPURLs []string `yaml:"ldap_urls"` // ldaps://dc1.corp.local:636 (tried in order); ldap:// needs start_tls
	StartTLS bool     `yaml:"start_tls"` // for ldap:// URLs
	CAFile   string   `yaml:"ca_file"`   // CA of the domain controllers' certificates
	// InsecureSkipVerify uses TLS (ldaps:// or StartTLS) without checking the
	// DCs' certificate, for sites with no CA file. Still encrypted.
	InsecureSkipVerify bool `yaml:"insecure_skip_verify"`
	// AllowPlainLDAP lets ldap:// URLs bind without StartTLS: passwords cross
	// the network in clear. Only for sites whose DCs offer no TLS at all.
	AllowPlainLDAP bool `yaml:"allow_plain_ldap"`
	// GCURLs are Global Catalog servers (ldaps://dc1.corp.local:3269, or
	// ldap://...:3268 with start_tls) for a forest with more than one domain.
	// Empty (default): one domain, base_dn only. Set: a user that is not
	// under base_dn (another domain's UPN suffix, or DOMAIN\user), or a group
	// in another domain, is looked up in the Global Catalog and groups are
	// read from the user's tokenGroups (works across domains).
	GCURLs []string `yaml:"gc_urls"`
	// TLSServerName is the name to check the DC certificate against, when it
	// differs from the host in the URL (a certificate with a SAN for a name
	// but the URL uses an IP or another name). The check stays on.
	TLSServerName string `yaml:"tls_server_name"`
	Domain        string `yaml:"domain"`  // UPN suffix, e.g. corp.local
	BaseDN        string `yaml:"base_dn"` // default: DC=corp,DC=local from domain
	// NetBIOS is the domain's short name (CORP in CORP\user). Set: a plain
	// username binds as CORP\user. Empty: user@domain until SANset has read
	// the short name from AD at the first sign-in on each api pod.
	NetBIOS string `yaml:"netbios_domain"`
	Group   string `yaml:"group"` // allowed AD group: its name (cn) or full DN
	// Groups are more allowed groups (name or DN each). A member of any one
	// of Group and Groups, directly or through nested groups, may sign in.
	Groups         []string `yaml:"groups"`
	SessionKeyFile string   `yaml:"session_key_file"` // shared by all api replicas (signs the session cookie)
	SessionTTL     Duration `yaml:"session_ttl"`      // default 12h
	// AdminGroup may change settings in the UI (name or DN, nested groups
	// count). Members must also be in Group. Empty: nobody edits in the UI.
	AdminGroup string `yaml:"admin_group"`
	// AdminGroups are more admin groups: a member of any of AdminGroup and
	// AdminGroups may change settings.
	AdminGroups []string `yaml:"admin_groups"`
	// Lockout, counted per api replica over 30 minutes: a username is locked
	// after MaxFailures wrong passwords (default 1, so at most 3 with 3
	// replicas, below the site's AD lockout of 5), a client address after
	// MaxFailuresPerIP (default 20).
	MaxFailures      int `yaml:"max_failures"`
	MaxFailuresPerIP int `yaml:"max_failures_per_ip"`
	// AllowInsecureLogin lets /api/login take passwords over plain HTTP.
	// Off: sign-in needs HTTPS (api.tls, or an ingress that sets
	// X-Forwarded-Proto: https). Lab only.
	AllowInsecureLogin bool `yaml:"allow_insecure_login"`
	// TrustedProxies are the addresses (IP or CIDR) of the load balancer or
	// ingress in front of the api pods. Only a request that arrives FROM one of
	// them has its X-Forwarded-For read for the client address (the per-address
	// lockout); from anyone else the header is ignored. Empty: the header is
	// never read and all clients behind one proxy share one address.
	TrustedProxies []string `yaml:"trusted_proxies"`
}

// TLS serves the UI and API over HTTPS. Both files or neither.
type TLS struct {
	CertFile string `yaml:"cert_file"` // PEM certificate chain
	KeyFile  string `yaml:"key_file"`  // PEM private key
}

// Enabled reports whether HTTPS is configured.
func (t TLS) Enabled() bool { return t.CertFile != "" }

// Enabled reports whether sign-in is configured.
func (a Auth) Enabled() bool { return len(a.LDAPURLs) > 0 }

// Collector configures `sanset collector`.
type Collector struct {
	Listen        string      `yaml:"listen"`         // /metrics, /healthz, /topology.db; default :8080
	VMAgentURL    string      `yaml:"vmagent_url"`    // e.g. http://vmagent:8429/api/v1/import/prometheus
	VMAuthURL     string      `yaml:"vmauth_url"`     // reads for the gap checker, e.g. http://vmauth:8427; empty = no gap checker
	Metrics       MetricsRead `yaml:"metrics"`        // optional credentials and CA for vmauth_url
	KuparashitDir string      `yaml:"kuparashit_dir"` // folder of exports, one JSON per vCenter
	TopologyPath  string      `yaml:"topology_path"`  // default /data/topology.db
	InventoryDir  string      `yaml:"inventory_dir"`  // saved switch inventories; default <topology dir>/inventory
	LeaseName     string      `yaml:"lease_name"`     // default sanset-collector
	PeerService   string      `yaml:"peer_service"`   // headless Service of the collector pods; standbys proxy /topology.db to the leader through it
	Election      *bool       `yaml:"election"`       // default true inside Kubernetes
	RefillMax     Duration    `yaml:"refill_max"`     // default 24h
	// DriftEvery: how often one cycle per source is sampled for answer
	// changes (docs/drift.md). Default 1h; sansim sets minutes.
	DriftEvery  Duration `yaml:"drift_every"`
	Reemit      Duration `yaml:"reemit"`       // default 5m
	TopologyGap Duration `yaml:"topology_gap"` // least time between two rebuilds once the first is built; default 5m
	// FineWriteURLs: import URLs of the 20 s store (each copy), e.g.
	// http://sanset-vmfine-0.sanset-vmfine:8428/api/v1/import/prometheus.
	// A vcenter source then also writes its VMs' 20 s samples there. Empty: off.
	FineWriteURLs []string `yaml:"fine_write_urls,omitempty"`
	// MinQueueDepth: the ESXi device queue depth below which the
	// mp_queue_depth check flags a LUN (docs/multipath.md). Default 32.
	MinQueueDepth int `yaml:"min_queue_depth"`
	// PortMonitor: reference values for the MDS port-monitor policy audit
	// (docs/port-monitor.md). Empty: Cisco's sample edge and core policies.
	PortMonitor PortMonitor `yaml:"port_monitor"`
	// VSphere: thresholds of the datastore space and ESXi config-max checks (vsphere.go).
	VSphere VSphere `yaml:"vsphere"`
	// TopologyWarmup: a collector that just took the lease and already has a
	// topology.db on disk waits this long before its first build, so the
	// sources refresh its inventory first (the standby's is stale). Default 6m.
	TopologyWarmup Duration `yaml:"topology_warmup"`
	// Fingerprints: the workload fingerprints job (docs/fingerprints.md).
	Fingerprints Fingerprints `yaml:"fingerprints"`
	// Telemetry: OTLP/HTTP receiver for PowerMax 10.5 metric streams (docs/powermax-telemetry.md).
	Telemetry Telemetry `yaml:"telemetry,omitempty"`
}

// Source is one system SANset reads from.
type Source struct {
	Name string `yaml:"name,omitempty"` // unique, used as the "instance" label
	Type string `yaml:"type,omitempty"` // aria | unisphere | mds | powerflex | openshift | ucs | kuparashit
	URL  string `yaml:"url,omitempty"`  // https://host[:port], no path
	// Disabled pauses polling (kept in config, shown as paused).
	Disabled bool `yaml:"disabled,omitempty"`
	// Site: the data center its objects are in (sites[].name). Objects of a
	// source that spans sites are split by sites[].match.
	Site string `yaml:"site,omitempty"`

	Username     string `yaml:"username,omitempty"`
	PasswordFile string `yaml:"password_file,omitempty"` // preferred: mounted Secret
	PasswordEnv  string `yaml:"password_env,omitempty"`  // alternative: env var name
	AuthSource   string `yaml:"auth_source,omitempty"`   // Aria only: LDAP/AD source name, empty = local
	// TokenFile / TokenEnv: kuparashit's API token (instead of a password).
	TokenFile string `yaml:"token_file,omitempty"`
	TokenEnv  string `yaml:"token_env,omitempty"`

	CAFile string `yaml:"ca_file,omitempty"`
	// TLSServerName is the host name to check the certificate against when
	// url uses an IP address. Empty = the host in url.
	TLSServerName      string `yaml:"tls_server_name,omitempty"`
	InsecureSkipVerify bool   `yaml:"insecure_skip_verify,omitempty"`
	// TLSLegacy also allows TLS 1.0/1.1 and RSA-key-exchange ciphers, for
	// old gear that offers nothing newer (docs/tls.md). Off by default.
	TLSLegacy bool `yaml:"tls_legacy,omitempty"`

	Interval Duration `yaml:"interval,omitempty"` // metric cycle, default 5m
	Budget   Budget   `yaml:"budget,omitempty"`

	Aria      AriaOptions      `yaml:"aria,omitempty"`
	Unisphere UnisphereOptions `yaml:"unisphere,omitempty"`
	MDS       MDSOptions       `yaml:"mds,omitempty"`
	UCS       UCSOptions       `yaml:"ucs,omitempty"`
	Kup       KupOptions       `yaml:"kuparashit,omitempty"`
	OCP       OCPOptions       `yaml:"openshift,omitempty"`
	ONTAP     ONTAPRestOptions `yaml:"ontap,omitempty"` // ontap-rest only
	VCenter   VCenterOptions   `yaml:"vcenter,omitempty"`
}

// VCenterOptions are hidden tuning for a vcenter source: every field has a
// good default (docs/vcenter.md) and none shows in Settings. A vcenter
// source needs only url, username, password and, optionally, ca_file.
type VCenterOptions struct {
	// Name: the vCenter name its objects carry. Default: the kuparashit
	// name of the same vCenter (by address or hosts), else the address's host.
	Name string `yaml:"name,omitempty"`
	// HostLUNs: per-device latency (DAVG/KAVG) for at most this many
	// devices per host, the ones its VMs use most. Default 8; -1 none.
	HostLUNs int `yaml:"host_luns,omitempty"`
	// PathLUNs: per-path numbers for the paths of this many devices per
	// host in the 5-minute cycle. Default 0 (live view only).
	PathLUNs int `yaml:"path_luns,omitempty"`
	// Concurrency: performance queries at once. Default 1.
	Concurrency int `yaml:"concurrency,omitempty"`
	// MaxEntities: VMs or hosts per performance query. Default 500.
	MaxEntities int `yaml:"max_entities,omitempty"`
	// MaxQueryMetrics: metric ids per real-time query. Default 4000
	// (vCenter's config.vpxd.stats.maxQueryMetrics limits historical
	// queries; SANset drops to it only if vCenter refuses a batch).
	MaxQueryMetrics int `yaml:"max_query_metrics,omitempty"`
	// PerDisk: per-disk series for VMs with several disks. Default false (the live view shows disks).
	PerDisk *bool `yaml:"per_disk,omitempty"`
	// ExportEvery: the shortest time between two inventory files. Default 15m.
	ExportEvery Duration `yaml:"export_every,omitempty"`
	// FullEvery: a full inventory read this often. Default 168h (a week).
	FullEvery Duration `yaml:"full_every,omitempty"`
	// Events: read VM reconfigure and vMotion events (EventManager.QueryEvents,
	// one call per cycle; docs/vcenter.md "Events"). Default true; false
	// turns the read off for this vCenter.
	Events *bool `yaml:"events,omitempty"`
}

// OCPOptions: the cluster's Prometheus or Thanos querier, read for PVC
// fullness (kubelet_volume_stats_used_bytes / capacity_bytes, two read-only
// queries every 15 minutes). Empty ThanosURL: no PVC fullness.
type OCPOptions struct {
	// ThanosURL, e.g. https://thanos-querier-openshift-monitoring.apps.ocp1.local
	ThanosURL string `yaml:"thanos_url,omitempty"`
	// ThanosTokenFile / ThanosTokenEnv: a token allowed to read metrics
	// (cluster-monitoring-view). Unset: the source's own token.
	ThanosTokenFile string `yaml:"thanos_token_file,omitempty"`
	ThanosTokenEnv  string `yaml:"thanos_token_env,omitempty"`
	// ThanosCAFile: the CA of the querier's route (the ingress CA, which is
	// not the API server's). Unset: the source's ca_file.
	ThanosCAFile string `yaml:"thanos_ca_file,omitempty"`
	// ThanosSelector: label matchers that pick this cluster's series when one
	// Thanos serves several clusters (ACM observability), e.g.
	// cluster="ocp-prod-01". Empty: every kubelet_volume_stats series.
	ThanosSelector string `yaml:"thanos_selector,omitempty"`
	// OAuthURL: the OAuth server's authorize URL, for a cluster whose
	// /.well-known/oauth-authorization-server cannot be read. Unset: found
	// there. Used only with a username (user name + password sign-in).
	OAuthURL string `yaml:"oauth_url,omitempty"`
	// OAuthCAFile: the CA of the OAuth route (the ingress CA) when it is not
	// the API server's. Unset: the source's ca_file.
	OAuthCAFile string `yaml:"oauth_ca_file,omitempty"`
}

// OCPUserSignIn: an OpenShift source with a username signs in through the
// cluster's OAuth server with it and the password; without one, the password
// is a service account token.
func (s Source) OCPUserSignIn() bool { return s.Type == TypeOCP && s.Username != "" }

// ThanosToken is the token for the Thanos querier.
func (s Source) ThanosToken() (string, error) {
	o := s.OCP
	switch {
	case o.ThanosTokenFile != "":
		b, err := os.ReadFile(o.ThanosTokenFile)
		if err != nil {
			return "", fmt.Errorf("source %s: %w", s.Name, err)
		}
		return strings.TrimRight(string(b), "\r\n"), nil
	case o.ThanosTokenEnv != "":
		v, ok := os.LookupEnv(o.ThanosTokenEnv)
		if !ok {
			return "", fmt.Errorf("source %s: env %s is not set", s.Name, o.ThanosTokenEnv)
		}
		return v, nil
	}
	return s.Password()
}

// KupOptions tune the kuparashit API pull. Its shape and sign-in are not
// confirmed yet, so the header, prefix and paths are all settable.
type KupOptions struct {
	// TokenHeader carries the token; default Authorization.
	TokenHeader string `yaml:"token_header,omitempty"`
	// TokenPrefix goes before the token. Unset: "Bearer " with the
	// Authorization header, nothing with any other header. "" = no prefix.
	TokenPrefix *string `yaml:"token_prefix,omitempty"`
	// Download paths, each covering every vCenter; may carry a query.
	ESXPath string `yaml:"esx_path,omitempty"` // default /esx
	VMsPath string `yaml:"vms_path,omitempty"` // default /vm
	DSPath  string `yaml:"ds_path,omitempty"`  // default /ds
}

// Prefix is the text before the token.
func (o KupOptions) Prefix() string {
	if o.TokenPrefix != nil {
		return *o.TokenPrefix
	}
	if o.TokenHeader == "" || strings.EqualFold(o.TokenHeader, "Authorization") {
		return "Bearer "
	}
	return ""
}

// Path is the download path of kind esx, vm or ds.
func (o KupOptions) Path(kind string) string {
	switch kind {
	case "esx":
		return o.ESXPath
	case "vm":
		return o.VMsPath
	case "ds":
		return o.DSPath
	}
	return ""
}

// Token reads a kuparashit source's token at call time (token_file, else
// token_env, else password_file/password_env), so a rotated Secret is picked up.
func (s Source) Token() (string, error) {
	switch {
	case s.TokenFile != "":
		b, err := os.ReadFile(s.TokenFile)
		if err != nil {
			return "", fmt.Errorf("source %s: %w", s.Name, err)
		}
		t := strings.TrimSpace(strings.TrimPrefix(string(b), "\ufeff"))
		if t == "" {
			return "", fmt.Errorf("source %s: token file %s is empty", s.Name, s.TokenFile)
		}
		return t, nil
	case s.TokenEnv != "":
		v, ok := os.LookupEnv(s.TokenEnv)
		if !ok {
			return "", fmt.Errorf("source %s: env %s is not set", s.Name, s.TokenEnv)
		}
		if strings.TrimSpace(v) == "" {
			return "", fmt.Errorf("source %s: env %s is empty", s.Name, s.TokenEnv)
		}
		return strings.TrimSpace(v), nil
	}
	return s.Password()
}

// UCSOptions tune the UCS XML API pull.
type UCSOptions struct {
	// Mode is "central" (default: one source per UCS Central, which reports
	// every registered domain) or "manager" (one source per UCS Manager domain).
	Mode string `yaml:"mode,omitempty"`
	// Endpoint is the XML API path: "/xmlIM/central-mgr" on UCS Central,
	// "/nuova" on UCS Manager. Leave empty for the default of the mode.
	Endpoint string `yaml:"endpoint,omitempty"`
	// ServerPorts reads the blade side of each vHBA's path (docs/ucs.md,
	// "Server ports, IOMs and VIC"): hourly the IOM fabric ports with the FI
	// server port each is cabled to (etherSwitchIntFIo) and the IOM host
	// ports with the blade behind each (etherServerIntFIo); every 5 minutes,
	// only when the hourly read got them, their error and byte counters and
	// the VIC vHBA counters (etherErrStats, etherTxStats, adaptorVnicStats):
	// 2 calls an hour and 3 per 5 minutes. UCS Central 2.0+ keeps no
	// statistics: there only the states are read; point a mode: manager
	// source at each domain's UCS Manager for the counters. Default on.
	ServerPorts *bool `yaml:"server_ports,omitempty"`
}

// ServerPortsOn: the server-port, IOM and VIC reads are on (the default).
func (o UCSOptions) ServerPortsOn() bool { return o.ServerPorts == nil || *o.ServerPorts }

// UCS modes.
const (
	UCSCentral = "central"
	UCSManager = "manager"
)

// Budget caps the load SANset puts on one source.
type Budget struct {
	MaxSessions       int     `yaml:"max_sessions,omitempty"`         // concurrent requests
	MaxCallsPerSecond float64 `yaml:"max_calls_per_second,omitempty"` // token bucket rate
	// Retries on 429/5xx/network errors. Unset means DefaultRetries;
	// an explicit 0 means no retries.
	Retries *int `yaml:"retries,omitempty"`
}

// DefaultRetries is used when a source's budget does not set retries.
const DefaultRetries = 3

// RetryCount is the number of retries: DefaultRetries when unset, never negative.
func (b Budget) RetryCount() int {
	if b.Retries == nil {
		return DefaultRetries
	}
	return max(*b.Retries, 0)
}

// AriaOptions tune the Aria / VCF Operations pull.
type AriaOptions struct {
	BatchSize    int      `yaml:"batch_size,omitempty"`    // resource IDs per stats query, default 1000
	PageSize     int      `yaml:"page_size,omitempty"`     // resources per list page, default 5000
	ResourceKind string   `yaml:"resource_kind,omitempty"` // default VirtualMachine
	StatKeys     []string `yaml:"stat_keys,omitempty"`
	// VCenters maps an Aria vCenter adapter instance to the kuparashit
	// vCenter name (the topology's vcenters.name), when the automatic match
	// on the adapter's VCURL host or name does not find it. Keys: a VCURL
	// (or its host), an adapter instance name or a vCenter instance UUID
	// (VMEntityVCID), case-insensitive.
	VCenters map[string]string `yaml:"vcenters,omitempty"`
	// Hosts: also read each ESXi HostSystem's paths (total, active,
	// policy, HBA WWNs; hourly) and its HBA and per-LUN latency (every
	// cycle). Default true (docs/sources.md, "ESXi hosts from Aria").
	Hosts *bool `yaml:"hosts,omitempty"`
	// HostLUNs caps the per-LUN DAVG/KAVG series per host (the LUNs its VMs
	// use first, then the others kuparashit lists). Default 16; -1 = none.
	HostLUNs int `yaml:"host_luns,omitempty"`
}

// HostsOn says whether the ESXi host paths and latency are read (default on).
func (a AriaOptions) HostsOn() bool { return a.Hosts == nil || *a.Hosts }

// UnisphereOptions tune the Unisphere for PowerMax pull.
type UnisphereOptions struct {
	Arrays     []string `yaml:"arrays,omitempty"`     // empty = every local array the server reports
	Categories []string `yaml:"categories,omitempty"` // performance categories, default StorageGroup,FEPort,SRP,FEDirector
	// DeviceMetrics: every 5 minutes, read latency and IOPS of every device
	// in a storage group (one ranged call per array and DeviceRange devices),
	// so lists and pages show each LUN's own numbers (docs/per-lun.md).
	// Default false: turn on after `sanset probe` shows the ranged answer
	// names each device. An array whose answer does not is skipped for an hour.
	DeviceMetrics bool `yaml:"device_metrics,omitempty"`
	// DeviceRange: devices per ranged call (default 1000).
	DeviceRange int `yaml:"device_range,omitempty"`
	// BulkPerf: the Unisphere 10.5 bulk performance read, several
	// categories (and the devices) of one array in one call
	// (docs/powermax-105.md). "" or "auto": used when the server reports
	// 10.5 or later and answers it; "on": tried on any version; "off": never.
	BulkPerf string `yaml:"bulk_perf,omitempty"`
	// FPIN: read the array's FPIN (fabric congestion) notifications where
	// the REST API offers them (10.5+). "" or "auto": when offered; "off": never.
	FPIN string `yaml:"fpin,omitempty"`
	// PerfSource: where the performance numbers come from (telemetry.go,
	// docs/powermax-telemetry.md): "poll" (default, REST), "telemetry" (the
	// array's OpenTelemetry stream, REST when it stops) or "auto".
	PerfSource string `yaml:"perf_source,omitempty"`
	// PerfSourceArrays overrides PerfSource per array (serial -> mode).
	PerfSourceArrays map[string]string `yaml:"perf_source_arrays,omitempty"`
}

// MDSOptions tune the NX-API pull of one MDS switch (one source per switch).
type MDSOptions struct {
	Fabric string `yaml:"fabric,omitempty"` // "A" or "B": colours the path and groups switches
	// VSANFabrics: a switch that carries both fabrics, one per VSAN (e.g.
	// VSAN 10 = fabric A, VSAN 20 = fabric B on the same MDS). VSAN -> "A"
	// or "B". Optional: without it each VSAN's fabric is detected (UCS FI
	// side of its logins, the same VSAN on other switches, the VSAN name;
	// docs/vsan-fabrics.md). An entry here always wins.
	VSANFabrics map[int]string `yaml:"vsan_fabrics,omitempty" json:"vsan_fabrics,omitempty"`
	// CounterCommands run every cycle, joined into one NX-API call.
	// Default: "show interface" (CRC, frames, bytes, rates, speed) and
	// "show interface counters detailed" (TxWait, credit loss; assumed, check with probe).
	CounterCommands []string `yaml:"counter_commands,omitempty"`
	// Zones: read "show zoneset active" hourly. Default true; one switch per
	// fabric is enough, so it may be turned off on the others.
	Zones *bool `yaml:"zones,omitempty"`
	// Optics: read "show interface transceiver details" (SFP Rx/Tx power,
	// temperature) hourly in its own call. Default true.
	Optics *bool `yaml:"optics,omitempty"`
	// Health: read the switch health checks (CPU, memory, bootflash, cores,
	// locks, FCNS, modules, credit loss, uptime) in one call every
	// HealthEvery (default 6h). Default true. docs/switch-health.md.
	// AnswerTimeout: how long one NX-API call may take to start answering
	// (default 150s). A call that times out is split, one command per call.
	AnswerTimeout Duration `yaml:"answer_timeout,omitempty"`
	Health        *bool    `yaml:"health,omitempty"`
	HealthEvery   Duration `yaml:"health_every,omitempty"`
	// ConfigBackup: read "show running-config" once a day (one call),
	// mask secrets and keep 30 days of copies for the config diff.
	// Default true. docs/config-backup.md.
	ConfigBackup *bool `yaml:"config_backup,omitempty"`
	// ITL: the per initiator-target-LUN SAN Analytics read (docs/path-latency.md).
	ITL MDSITL `yaml:"itl,omitempty"`
}

// ReadConfigBackup reports whether the daily running-config copy is read.
func (o MDSOptions) ReadConfigBackup() bool { return o.ConfigBackup == nil || *o.ConfigBackup }

// ReadHealth reports whether the switch health checks are read.
func (o MDSOptions) ReadHealth() bool { return o.Health == nil || *o.Health }

// HealthInterval is how often the health checks are read (default 6h, at least 1h).
func (o MDSOptions) HealthInterval() time.Duration {
	switch d := o.HealthEvery.Duration; {
	case d == 0:
		return 6 * time.Hour
	case d < time.Hour:
		return time.Hour
	default:
		return d
	}
}

// ReadOptics reports whether this switch's SFP readings are read.
func (o MDSOptions) ReadOptics() bool { return o.Optics == nil || *o.Optics }

// ReadZones reports whether this switch's active zoneset is read.
func (o MDSOptions) ReadZones() bool { return o.Zones == nil || *o.Zones }

// Duration accepts "5m", "30s" etc. in YAML.
type Duration struct{ time.Duration }

// MarshalYAML writes "5m" rather than nanoseconds.
func (d Duration) MarshalYAML() (any, error) { return d.String(), nil }

// IsZero lets omitempty leave an unset duration out.
func (d Duration) IsZero() bool { return d.Duration == 0 }

func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	if strings.TrimSpace(n.Value) == "" {
		d.Duration = 0 // empty: the default
		return nil
	}
	v, err := time.ParseDuration(strings.ReplaceAll(strings.TrimSpace(n.Value), " ", ""))
	if err != nil {
		return fmt.Errorf("line %d: %q is not a duration; write it with a unit, like 300s, 5m or 12h", n.Line, n.Value)
	}
	d.Duration = v
	return nil
}

// Default stat keys: latency avg and peak, IOPS and throughput per VM.
var DefaultAriaStatKeys = []string{
	"virtualDisk|totalReadLatency_average",
	"virtualDisk|totalWriteLatency_average",
	"virtualDisk|readLatency_peak",  // 20 s peak, see docs/plan.md
	"virtualDisk|writeLatency_peak", // 20 s peak
	"virtualDisk|numberReadAveraged_average",
	"virtualDisk|numberWriteAveraged_average",
	"virtualDisk|read_average",
	"virtualDisk|write_average",
	// Host-side checks of "why is it slow": the VM's queued I/O and its wait for CPU.
	"virtualDisk|vDiskOIO",
	"cpu|readyPct",
	// The VM page's CPU chart (usage next to ready).
	"cpu|usage_average",
}

var DefaultMDSCounterCommands = []string{"show interface", "show interface counters detailed"}

var DefaultUnisphereCategories = []string{"StorageGroup", "FEPort", "SRP", "FEDirector"}

// Load reads, defaults and validates a config file.
// Parse is Load without the file read. Unknown keys are errors, so typos fail fast.
func Parse(b []byte) (*Config, error) {
	var c Config
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		if strings.Contains(err.Error(), "cannot start any token") && strings.Contains(string(b), "\t") {
			return nil, fmt.Errorf("config: %w (the file has a tab: YAML indents with spaces only)", err)
		}
		return nil, fmt.Errorf("config: %w", err)
	}
	c.applyDefaults()
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

func (c *Config) applyDefaults() {
	c.fillSites()
	if c.API.Listen == "" {
		c.API.Listen = ":8081"
	}
	if c.API.SnapshotDir == "" {
		c.API.SnapshotDir = "/data/api"
	}
	if a := &c.API.Auth; a.Enabled() {
		// "@corp.local" or " CORP.LOCAL ": the UPN suffix itself.
		a.Domain = strings.TrimPrefix(strings.TrimSpace(a.Domain), "@")
		if a.SessionTTL.Duration == 0 {
			a.SessionTTL.Duration = 12 * time.Hour
		}
		if a.MaxFailures == 0 {
			a.MaxFailures = 1
		}
		if a.MaxFailuresPerIP == 0 {
			a.MaxFailuresPerIP = 20
		}
		if a.BaseDN == "" && a.Domain != "" {
			parts := strings.Split(a.Domain, ".")
			for i, p := range parts {
				parts[i] = "DC=" + p
			}
			a.BaseDN = strings.Join(parts, ",")
		}
	}
	c.API.Thresholds.applyDefaults()
	c.API.Settings.applyDefaults()
	c.API.Upgrade = c.API.Upgrade.WithDefaults()
	if c.API.Poll.Duration == 0 {
		c.API.Poll.Duration = 30 * time.Second
	}
	cc := &c.Collector
	if cc.Listen == "" {
		cc.Listen = ":8080"
	}
	if cc.TopologyPath == "" {
		cc.TopologyPath = "/data/topology.db"
	}
	if cc.InventoryDir == "" {
		cc.InventoryDir = filepath.Join(filepath.Dir(cc.TopologyPath), "inventory")
	}
	if cc.KuparashitDir == "" {
		for _, s := range c.Sources {
			if s.Type == TypeKuparashit || s.Type == TypeVCenter {
				cc.KuparashitDir = filepath.Join(cc.InventoryDir, "kuparashit")
				break
			}
		}
	}
	if cc.LeaseName == "" {
		cc.LeaseName = "sanset-collector"
	}
	if cc.RefillMax.Duration == 0 {
		cc.RefillMax.Duration = 24 * time.Hour
	}
	if cc.Reemit.Duration == 0 {
		cc.Reemit.Duration = 5 * time.Minute
	}
	if cc.TopologyGap.Duration == 0 {
		cc.TopologyGap.Duration = 5 * time.Minute
	}
	if cc.TopologyWarmup.Duration == 0 {
		cc.TopologyWarmup.Duration = 6 * time.Minute
	}
	explicit := make([]bool, len(c.Sources))
	for i := range c.Sources {
		s := &c.Sources[i]
		if s.Type == TypeNetApp {
			s.Type = TypeONTAPRest // one NetApp type: the address says what it is
		}
		s.URL = normalizeSourceURL(s.Type, s.URL)
		explicit[i] = s.Interval.Duration != 0
		if s.Interval.Duration == 0 {
			s.Interval.Duration = 5 * time.Minute
		}
		if s.Budget.Retries == nil { // an explicit 0 stays 0: no retries
			n := DefaultRetries
			s.Budget.Retries = &n
		}
		switch s.Type {
		case TypeAria:
			if s.Budget.MaxSessions == 0 {
				s.Budget.MaxSessions = 2
			}
			if s.Budget.MaxCallsPerSecond == 0 {
				s.Budget.MaxCallsPerSecond = 5
			}
			if s.Aria.BatchSize == 0 {
				s.Aria.BatchSize = 1000
			}
			if s.Aria.PageSize == 0 {
				s.Aria.PageSize = 5000
			}
			if s.Aria.HostLUNs == 0 {
				s.Aria.HostLUNs = 16
			}
			if s.Aria.ResourceKind == "" {
				s.Aria.ResourceKind = "VirtualMachine"
			}
			if len(s.Aria.StatKeys) == 0 {
				s.Aria.StatKeys = DefaultAriaStatKeys
			}
		case TypeVCenter:
			// One session; a few performance queries at once (docs/vcenter.md).
			if s.Budget.MaxSessions == 0 {
				s.Budget.MaxSessions = 3
			}
			if s.Budget.MaxCallsPerSecond == 0 {
				s.Budget.MaxCallsPerSecond = 5
			}
		case TypeMDS:
			// One call per cycle; the switch CPU is the limit, not the API.
			if s.Budget.MaxSessions == 0 {
				s.Budget.MaxSessions = 1
			}
			if s.Budget.MaxCallsPerSecond == 0 {
				s.Budget.MaxCallsPerSecond = 1
			}
			if len(s.MDS.CounterCommands) == 0 {
				s.MDS.CounterCommands = DefaultMDSCounterCommands
			}
		case TypeUCS:
			if s.Budget.MaxSessions == 0 {
				s.Budget.MaxSessions = 1
			}
			if s.Budget.MaxCallsPerSecond == 0 {
				s.Budget.MaxCallsPerSecond = 2
			}
			if s.UCS.Mode == "" {
				s.UCS.Mode = UCSCentral
			}
			if s.UCS.Endpoint == "" {
				s.UCS.Endpoint = "/xmlIM/central-mgr"
				if s.UCS.Mode == UCSManager {
					s.UCS.Endpoint = "/nuova"
				}
			}
		case TypeKuparashit:
			// Three downloads an hour; they are big, so one at a time.
			if s.Interval.Duration == 5*time.Minute && !explicit[i] {
				s.Interval.Duration = time.Hour
			}
			if s.Budget.MaxSessions == 0 {
				s.Budget.MaxSessions = 1
			}
			if s.Budget.MaxCallsPerSecond == 0 {
				s.Budget.MaxCallsPerSecond = 1
			}
			if s.Kup.TokenHeader == "" {
				s.Kup.TokenHeader = "Authorization"
			}
			for _, p := range []*string{&s.Kup.ESXPath, &s.Kup.VMsPath, &s.Kup.DSPath} {
				if *p != "" && !strings.HasPrefix(*p, "/") {
					*p = "/" + *p
				}
			}
			if s.Kup.ESXPath == "" {
				s.Kup.ESXPath = "/esx"
			}
			if s.Kup.VMsPath == "" {
				s.Kup.VMsPath = "/vm"
			}
			if s.Kup.DSPath == "" {
				s.Kup.DSPath = "/ds"
			}
		case TypeOCP:
			// The inventory is hourly; the 5-minute cycle only re-emits counts.
			if s.Budget.MaxSessions == 0 {
				s.Budget.MaxSessions = 1
			}
			if s.Budget.MaxCallsPerSecond == 0 {
				s.Budget.MaxCallsPerSecond = 5
			}
		case TypeVAST:
			// VMS is one management VM for the whole cluster: stay light.
			if s.Budget.MaxSessions == 0 {
				s.Budget.MaxSessions = 1
			}
			if s.Budget.MaxCallsPerSecond == 0 {
				s.Budget.MaxCallsPerSecond = 4
			}
		case TypePowerFlex:
			if s.Budget.MaxSessions == 0 {
				s.Budget.MaxSessions = 1
			}
			if s.Budget.MaxCallsPerSecond == 0 {
				s.Budget.MaxCallsPerSecond = 5
			}
		case TypeONTAPRest:
			// ONTAP's REST server is shared with System Manager and every
			// other tool: one call at a time, a few a second.
			if s.Budget.MaxSessions == 0 {
				s.Budget.MaxSessions = 1
			}
			if s.Budget.MaxCallsPerSecond == 0 {
				s.Budget.MaxCallsPerSecond = 4
			}
			s.ONTAP.defaults()
		case TypeUnisphere:
			// Dell's limit is 5 clients and 50 GET/s per Unisphere; stay well below.
			if s.Budget.MaxSessions == 0 {
				s.Budget.MaxSessions = 1
			}
			if s.Budget.MaxCallsPerSecond == 0 {
				s.Budget.MaxCallsPerSecond = 10
			}
			if len(s.Unisphere.Categories) == 0 {
				s.Unisphere.Categories = DefaultUnisphereCategories
			}
		}
	}
}

// Validate reports every problem at once.
func (c *Config) Validate() error {
	var errs []error
	if err := c.validateSites(); err != nil {
		errs = append(errs, err)
	}
	if err := CheckNetAppExclude(c.NetAppExclude); err != nil {
		errs = append(errs, err)
	}
	if err := c.GameLab.Validate(c.Sources); err != nil {
		errs = append(errs, err)
	}
	if err := c.Metrics.Validate(); err != nil {
		errs = append(errs, err)
	}
	if err := c.API.Ticket.Validate(); err != nil {
		errs = append(errs, err)
	}
	if err := c.Collector.Telemetry.Validate(); err != nil {
		errs = append(errs, err)
	}
	for _, s := range c.Sources {
		if s.Type == TypeUnisphere {
			if err := s.Unisphere.validatePerfSource(s.Name); err != nil {
				errs = append(errs, err)
			}
		}
	}
	if err := c.Brain.Validate(); err != nil {
		errs = append(errs, err)
	}
	if a := c.API.Auth; a.Enabled() {
		if a.Domain == "" {
			errs = append(errs, errors.New("api.auth: domain is required (the UPN suffix, e.g. corp.local)"))
		}
		if len(a.AllowedGroups()) == 0 {
			errs = append(errs, errors.New("api.auth: group (or groups) is required (the AD groups allowed to sign in)"))
		}
		if a.SessionKeyFile == "" {
			errs = append(errs, errors.New("api.auth: session_key_file is required"))
		}
		for _, u := range a.GCURLs {
			if !strings.HasPrefix(u, "ldap://") && !strings.HasPrefix(u, "ldaps://") {
				errs = append(errs, fmt.Errorf("api.auth.gc_urls: %s must start with ldaps:// (port 3269) or ldap:// (port 3268)", u))
			} else if strings.HasPrefix(u, "ldap://") && !a.StartTLS && !a.AllowPlainLDAP {
				errs = append(errs, fmt.Errorf("api.auth.gc_urls: %s sends passwords in clear; use ldaps://, set start_tls, or set allow_plain_ldap", u))
			}
		}
		for _, u := range a.LDAPURLs {
			if strings.HasPrefix(u, "ldap://") && !a.StartTLS && !a.AllowPlainLDAP {
				errs = append(errs, fmt.Errorf("api.auth: %s sends passwords in clear; use ldaps://, set start_tls, or set allow_plain_ldap", u))
			} else if !strings.HasPrefix(u, "ldap://") && !strings.HasPrefix(u, "ldaps://") {
				errs = append(errs, fmt.Errorf("api.auth: %s must start with ldaps:// or ldap://", u))
			}
		}
		// The image has no system CA roots: TLS without ca_file verifies no DC
		// certificate, so it needs insecure_skip_verify. Plain ldap:// needs neither.
		if a.UsesTLS() && a.CAFile == "" && !a.InsecureSkipVerify {
			errs = append(errs, errors.New("api.auth: ldaps:// and StartTLS need ca_file (the CA of the domain controllers' certificates; the image has no CA roots), or insecure_skip_verify: true to skip the certificate check"))
		}
		for _, p := range a.TrustedProxies {
			if _, err := ParseProxy(p); err != nil {
				errs = append(errs, fmt.Errorf("api.auth: trusted_proxies %q: %w", p, err))
			}
		}
		if a.MaxFailures < 0 || a.MaxFailuresPerIP < 0 {
			errs = append(errs, errors.New("api.auth: max_failures and max_failures_per_ip must be 0 (default) or more"))
		}
	}
	if err := c.API.Triage.Validate(); err != nil {
		errs = append(errs, err)
	}
	for i, e := range c.API.Expiries {
		if strings.TrimSpace(e.Name) == "" {
			errs = append(errs, fmt.Errorf("api.expiries[%d]: name is required", i))
		} else if _, err := e.EndTime(); err != nil {
			errs = append(errs, fmt.Errorf("api.expiries[%d] %s: ends must be a date like 2027-03-31", i, e.Name))
		}
	}
	if t := c.API.TLS; (t.CertFile == "") != (t.KeyFile == "") {
		errs = append(errs, errors.New("api.tls: set both cert_file and key_file, or neither"))
	}
	for i, o := range c.API.Owners {
		if _, err := regexp.Compile(o.Match); err != nil || o.Match == "" {
			errs = append(errs, fmt.Errorf("api.owners[%d]: match must be a regular expression: %v", i, err))
		}
		switch o.On {
		case "", "group", "cluster", "namespace":
		default:
			errs = append(errs, fmt.Errorf("api.owners[%d]: on must be group, cluster or namespace", i))
		}
	}
	errs = append(errs, c.API.Apps.validate()...)
	errs = append(errs, c.API.Thresholds.validate()...)
	errs = append(errs, c.API.Tuner.validate()...)
	errs = append(errs, c.API.DefChange.validate()...)
	errs = append(errs, c.API.Upgrade.validate()...)
	switch c.API.Settings.Editors {
	case "", EditorsAdmins, EditorsEveryone, EditorsNobody:
	default:
		errs = append(errs, errors.New("api.settings.editors must be admins, everyone or nobody"))
	}
	seen := map[string]bool{}
	files := map[string]string{} // saved-file spelling of a name -> the name
	for i, s := range c.Sources {
		at := fmt.Sprintf("sources[%d] %q", i, s.Name)
		if s.Name == "" {
			errs = append(errs, fmt.Errorf("sources[%d]: name is required", i))
		} else if seen[s.Name] {
			errs = append(errs, fmt.Errorf("%s: duplicate name", at))
		} else if err := checkSourceName(s.Name); err != nil {
			errs = append(errs, fmt.Errorf("%s: %v", at, err))
		} else if f := strings.NewReplacer("/", "_", "\\", "_").Replace(s.Name); files[f] != "" {
			// "dc1/pmax" and "dc1_pmax" would save the same inventory file.
			errs = append(errs, fmt.Errorf("%s: name clashes with %q (their saved files have the same name)", at, files[f]))
		} else {
			files[f] = s.Name
		}
		seen[s.Name] = true
		switch s.Type {
		case TypeAria, TypeUnisphere, TypePowerFlex, TypeOCP:
		case TypeVAST:
			// A user name with its password, or an API token alone
			// (token_file/token_env, or the password fields with no user name).
			n := 0
			for _, v := range []string{s.TokenFile, s.TokenEnv, s.PasswordFile, s.PasswordEnv} {
				if v != "" {
					n++
				}
			}
			if n != 1 {
				errs = append(errs, fmt.Errorf("%s: set exactly one of password_file, password_env, token_file or token_env", at))
			}
			if s.Username != "" && (s.TokenFile != "" || s.TokenEnv != "") {
				errs = append(errs, fmt.Errorf("%s: a VAST API token goes without a username", at))
			}
		case TypeONTAPRest:
			errs = append(errs, s.ONTAP.validate(at)...)
		case TypeVCenter:
			if s.VCenter.Concurrency < 0 || s.VCenter.MaxEntities < 0 || s.VCenter.MaxQueryMetrics < 0 || s.VCenter.PathLUNs < 0 {
				errs = append(errs, fmt.Errorf("%s: vcenter options below 0", at))
			}
		case TypeKuparashit:
			n := 0
			for _, v := range []string{s.TokenFile, s.TokenEnv, s.PasswordFile, s.PasswordEnv} {
				if v != "" {
					n++
				}
			}
			if n != 1 {
				errs = append(errs, fmt.Errorf("%s: set exactly one of token_file or token_env", at))
			}
			if strings.ContainsAny(s.Kup.TokenHeader, " :\r\n") {
				errs = append(errs, fmt.Errorf("%s: kuparashit.token_header %q is not a header name", at, s.Kup.TokenHeader))
			}
		case TypeUCS:
			if m := s.UCS.Mode; m != UCSCentral && m != UCSManager {
				errs = append(errs, fmt.Errorf("%s: ucs.mode must be central or manager", at))
			}
		case TypeMDS:
			for _, c := range s.MDS.CounterCommands {
				if !SafeShow(c) {
					errs = append(errs, fmt.Errorf("%s: counter command %q is not a plain show command", at, c))
				}
			}
			if f := s.MDS.Fabric; f != "" && f != "A" && f != "B" {
				errs = append(errs, fmt.Errorf("%s: mds.fabric must be A or B", at))
			}
			for v, f := range s.MDS.VSANFabrics {
				if v < 1 || v > 4094 || f != "A" && f != "B" {
					errs = append(errs, fmt.Errorf("%s: mds.vsan_fabrics: VSAN %d must be 1-4094 and its fabric A or B", at, v))
				}
			}
		default:
			errs = append(errs, fmt.Errorf("%s: unknown type %q", at, s.Type))
		}
		// http:// is allowed (MDS NX-API "nxapi http port", default 80; a
		// lab or a source with no certificate). The password then crosses
		// the network unencrypted: the Settings page and the load log say so.
		if !strings.HasPrefix(s.URL, "https://") && !strings.HasPrefix(s.URL, "http://") {
			errs = append(errs, fmt.Errorf("%s: url must start with https:// or http://", at))
		} else if err := checkSourceURL(s.URL); err != nil {
			errs = append(errs, fmt.Errorf("%s: url %q: %v", at, s.URL, err))
		}
		if s.Username == "" && s.Type != TypeOCP && s.Type != TypeKuparashit && s.Type != TypeVAST { // openshift: the "password" is a service account token
			errs = append(errs, fmt.Errorf("%s: username is required", at))
		}
		if u := s.OCP.OAuthURL; u != "" && (s.Type != TypeOCP || !strings.HasPrefix(u, "https://")) {
			errs = append(errs, fmt.Errorf("%s: openshift.oauth_url must be an https:// URL on an openshift source", at))
		}
		if s.Type != TypeKuparashit && s.Type != TypeVAST && (s.PasswordFile == "") == (s.PasswordEnv == "") {
			errs = append(errs, fmt.Errorf("%s: set exactly one of password_file or password_env", at))
		}
		if s.Budget.MaxSessions < 1 || s.Budget.MaxCallsPerSecond <= 0 {
			errs = append(errs, fmt.Errorf("%s: budget must allow at least 1 session and >0 calls/s", at))
		}
		if s.Budget.Retries != nil && *s.Budget.Retries < 0 {
			errs = append(errs, fmt.Errorf("%s: budget retries below 0", at))
		}
		if s.Interval.Duration < 30*time.Second {
			errs = append(errs, fmt.Errorf("%s: interval below 30s", at))
		}
	}
	return errors.Join(errs...)
}

// checkSourceName: a name is a metric label, a file name and what the
// operator reads. Spaces, Hebrew, dots and capitals are fine; what is not is
// a leading or trailing space (two names that look the same) and control
// characters (a line break breaks the YAML round trip and the logs).
func checkSourceName(n string) error {
	if strings.TrimSpace(n) != n {
		return errors.New("name has a space at its start or end")
	}
	for _, r := range n {
		if r < 0x20 || r == 0x7f {
			return errors.New("name has a control character")
		}
	}
	return nil
}

// checkSourceURL catches a URL that cannot work, with the reason, at load
// time instead of as a failing pull: no host, a port that is not a number
// (or an IPv6 address without brackets), spaces, a user:password@ part (the
// secret would sit in the file, the logs and the Sources page), a query or
// a fragment (SANset adds its own paths).
func checkSourceURL(raw string) error {
	if strings.ContainsAny(raw, " \t\r\n") {
		return errors.New("has a space in it")
	}
	rest := strings.TrimPrefix(strings.TrimPrefix(raw, "https://"), "http://")
	host := rest
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		host = rest[:i]
	}
	if i := strings.LastIndex(host, "@"); i >= 0 {
		return errors.New("has a user name in it; set username and the password file instead")
	}
	if strings.Count(host, ":") > 1 && !strings.HasPrefix(host, "[") {
		return errors.New("an IPv6 address needs brackets, like https://[fd00::10]:8443")
	}
	if i := strings.LastIndex(host, ":"); i >= 0 && !strings.HasSuffix(host, "]") {
		if p := host[i+1:]; p == "" {
			return errors.New("has a colon and no port")
		} else if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("port %q is not a port number", p)
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if u.Hostname() == "" {
		return errors.New("has no host")
	}
	if u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(rest, "?#") {
		return errors.New("has a ? or # part; give the address only (https://host:port)")
	}
	return nil
}

// apiPaths are the API paths SANset adds itself, per source type. A URL
// copied from a browser or a vendor doc often ends in one of them
// (https://aria/suite-api): SANset would then call /suite-api/suite-api/...
// and get 404 on every call. They are cut off the configured URL. Any other
// path is kept (a reverse proxy prefix may be real).
var apiPaths = map[string][]string{
	TypeAria:      {"/suite-api/api", "/suite-api", "/ui", "/admin"},
	TypeUnisphere: {"/univmax/rest/v1", "/univmax/restapi", "/univmax"},
	TypePowerFlex: {"/api"},
	TypeMDS:       {"/ins"},
	TypeUCS:       {"/xmlIM/central-mgr", "/xmlIM", "/nuova"},
	TypeVAST:      {"/api/latest", "/api/v7", "/api/v6", "/api/v5", "/api/v4", "/api/v3", "/api/v2", "/api/v1", "/api"},
	TypeONTAPRest: {"/api"},
	TypeVCenter:   {"/sdk", "/ui", "/mob"},
}

// normalizeSourceURL trims spaces and trailing slashes, lower-cases the
// scheme and cuts an API path SANset adds itself.
func normalizeSourceURL(typ, u string) string {
	u = strings.TrimRight(strings.TrimSpace(u), "/")
	if len(u) >= 8 && strings.EqualFold(u[:8], "https://") {
		u = "https://" + u[8:]
	} else if len(u) >= 7 && strings.EqualFold(u[:7], "http://") {
		u = "http://" + u[7:]
	}
	for _, p := range apiPaths[typ] {
		if len(u) > len(p) && strings.EqualFold(u[len(u)-len(p):], p) && strings.Count(u[:len(u)-len(p)], "/") == 2 {
			return u[:len(u)-len(p)]
		}
	}
	return u
}

// SafeShow reports whether cmd is one read-only NX-OS show command: it starts
// with "show ", and has no command separator, pipe or redirect that could
// chain a second command or write a file.
func SafeShow(cmd string) bool {
	if !strings.HasPrefix(cmd, "show ") || strings.ContainsAny(cmd, ";|>\n\r") {
		return false
	}
	// "show analytics query '...' clear" zeroes the switch's flow counters,
	// and "differential" moves the baseline other readers (NDFC SAN Insights)
	// depend on. Neither word is ever needed in a query SANset sends.
	for _, f := range strings.Fields(strings.ToLower(cmd)) {
		if f == "clear" || f == "differential" {
			return false
		}
	}
	return true
}

// Deadline is the cycle deadline: 60% of the interval (load rules in CLAUDE.md).
func (s Source) Deadline() time.Duration { return s.Interval.Duration * 6 / 10 }

// Password reads the secret at call time, so a rotated Secret is picked up.
func (s Source) Password() (string, error) {
	if s.PasswordFile != "" {
		b, err := os.ReadFile(s.PasswordFile)
		if err != nil {
			return "", fmt.Errorf("source %s: %w", s.Name, err)
		}
		// A file made on Windows starts with a byte order mark: part of the
		// password to the source, a refused sign-in, and AD counts it.
		p := strings.TrimRight(strings.TrimPrefix(string(b), "\ufeff"), "\r\n")
		if p == "" {
			return "", fmt.Errorf("source %s: password file %s is empty", s.Name, s.PasswordFile)
		}
		return p, nil
	}
	v, ok := os.LookupEnv(s.PasswordEnv)
	if !ok {
		return "", fmt.Errorf("source %s: env %s is not set", s.Name, s.PasswordEnv)
	}
	if v == "" {
		return "", fmt.Errorf("source %s: env %s is empty", s.Name, s.PasswordEnv)
	}
	return v, nil
}

// ParseProxy reads a trusted_proxies entry: an IP or a CIDR.
func ParseProxy(s string) (netip.Prefix, error) {
	s = strings.TrimSpace(s)
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.Masked(), nil
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, errors.New("not an IP address or CIDR")
	}
	return netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()), nil
}
