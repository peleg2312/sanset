package mds

// Switch config backup and diff (docs/config-backup.md), like Oxidized or
// RANCID but read-only and light: once a day per switch, ONE NX-API call
// reads "show running-config" as text. Secrets are masked BEFORE the copy is
// written, so no password, SNMP community or key ever reaches the disk.
// Copies are kept 30 days in <inventory_dir>/mds-config/<switch>/<day>.cfg.gz;
// the topology build diffs each day against the day before.

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/atomicfile"
)

// RunningConfigCommand is the one command the backup sends (cli_show_ascii).
const RunningConfigCommand = "show running-config"

// ConfigKeep is how long daily copies are kept.
const ConfigKeep = 30 * 24 * time.Hour

// ConfigDir is the folder under the inventory dir that holds the copies.
const ConfigDir = "mds-config"

// ConfigCopy is one day's masked running config of one switch.
type ConfigCopy struct {
	Switch string
	Fabric string
	At     time.Time // when it was read
	Text   string    // masked, cleaned (no "!Time:" lines)
}

// Day is the copy's UTC day, YYYY-MM-DD.
func (c *ConfigCopy) Day() string { return c.At.UTC().Format(time.DateOnly) }

// ConfigHistory is every kept copy of one switch, oldest first.
type ConfigHistory struct {
	Switch, Fabric string
	Copies         []*ConfigCopy
}

// secretWords are followed by a secret (after an optional encryption type
// digit 0-9). Over-masking is fine: a masked word only hides a diff line.
var secretWords = map[string]bool{
	"password": true, "secret": true, "key": true, "key-string": true, "community": true,
	"md5": true, "sha": true, "sha-224": true, "sha-256": true, "sha-384": true, "sha-512": true,
	"aes-128": true, "des": true, "3des": true, "localizedkey": false, "priv": true, "auth": true,
	"passphrase": true, "pre-shared-key": true, "rootdn-password": true,
}

// algoWords follow "auth" or "priv" before the key itself.
var algoWords = map[string]bool{"md5": true, "sha": true, "sha-224": true, "sha-256": true, "sha-384": true,
	"sha-512": true, "aes-128": true, "des": true, "3des": true}

// Masked replaces a secret in a config line.
const Masked = "<masked>"

// MaskSecrets hides passwords, SNMP communities and auth/priv keys, TACACS+
// and RADIUS keys, DHCHAP and IKE secrets. The line keeps its shape, so a
// changed secret still shows as a changed line ("username admin password
// <masked>") without the value.
func MaskSecrets(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	for i, line := range strings.Split(text, "\n") {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(maskLine(line))
	}
	return b.String()
}

func maskLine(line string) string {
	trim := strings.TrimLeft(line, " ")
	low := strings.ToLower(trim)
	// "ssh key rsa 2048" names a key type, not a key.
	if strings.HasPrefix(low, "ssh key ") || strings.HasPrefix(low, "feature ") || strings.HasPrefix(low, "no feature ") ||
		strings.HasPrefix(low, "description ") || strings.HasPrefix(low, "switchport description ") {
		return line
	}
	// Certificates and other blocks of base64 under a crypto section.
	if strings.HasPrefix(low, "-----begin") || strings.HasPrefix(low, "-----end") {
		return line
	}
	f := strings.Fields(trim)
	changed := false
	// "snmp-server host <ip> traps version 2c <community>": the community
	// (or the v3 user) follows the version and, for v3, the security level.
	if len(f) > 2 && strings.EqualFold(f[0], "snmp-server") && strings.EqualFold(f[1], "host") {
		for i := 2; i+2 < len(f); i++ {
			if strings.EqualFold(f[i], "version") {
				j := i + 2
				if f[i+1] == "3" && j < len(f) && (f[j] == "auth" || f[j] == "noauth" || f[j] == "priv") {
					j++
				}
				if j < len(f) {
					f[j], changed = Masked, true
				}
				break
			}
		}
	}
	for i := 0; i < len(f); i++ {
		w := strings.ToLower(f[i])
		if !secretWords[w] || i+1 >= len(f) {
			continue
		}
		j := i + 1
		// "auth md5 <key>", "priv aes-128 <key>": the key follows the algorithm.
		if (w == "auth" || w == "priv") && algoWords[strings.ToLower(f[j])] {
			continue // the algorithm word masks what follows it
		}
		// An encryption type ("password 5 $5$...", "key 7 \"...\"").
		if len(f[j]) == 1 && f[j][0] >= '0' && f[j][0] <= '9' && j+1 < len(f) {
			j++
		}
		if f[j] != Masked {
			f[j] = Masked
			changed = true
		}
		i = j
	}
	if !changed {
		return line
	}
	return line[:len(line)-len(trim)] + strings.Join(f, " ")
}

// volatile lines change on every read and are not configuration.
var volatile = []string{"!time:", "!running configuration last done at:", "!command:", "!startup config saved at:"}

// CleanConfig masks secrets, drops the lines that change on every read
// ("!Time: ..."), trailing spaces, CRs and blank lines.
func CleanConfig(text string) string {
	text = strings.ReplaceAll(text, "\r", "")
	var out []string
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimRight(l, " \t")
		if strings.TrimSpace(l) == "" {
			continue
		}
		low := strings.ToLower(strings.TrimSpace(l))
		skip := false
		for _, v := range volatile {
			if strings.HasPrefix(low, v) {
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, l)
		}
	}
	return MaskSecrets(strings.Join(out, "\n"))
}

// configPath is <dir>/mds-config/<switch>/<day>.cfg.gz.
func configPath(dir, sw, day string) string {
	return filepath.Join(dir, ConfigDir, safeName(sw), day+".cfg.gz")
}

func safeName(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r == 0 || r == ':' {
			return '_'
		}
		return r
	}, s)
}

// SaveConfig writes c (already cleaned) gzip-compressed and atomically. The
// read time and fabric travel in the gzip header.
func SaveConfig(dir string, c *ConfigCopy) error {
	p := configPath(dir, c.Switch, c.Day())
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	zw.Name, zw.Comment, zw.ModTime = c.Switch, "fabric="+c.Fabric, c.At
	if _, err := io.WriteString(zw, c.Text); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	return atomicfile.WriteFile(p, buf.Bytes(), 0o600)
}

// HasConfig reports whether sw has a copy for day.
func HasConfig(dir, sw, day string) bool {
	_, err := os.Stat(configPath(dir, sw, day))
	return err == nil
}

// PruneConfigs removes sw's copies older than keep.
func PruneConfigs(dir, sw string, keep time.Duration, now time.Time) error {
	files, err := filepath.Glob(filepath.Join(dir, ConfigDir, safeName(sw), "*.cfg.gz"))
	if err != nil {
		return err
	}
	cut := now.Add(-keep).UTC().Format(time.DateOnly)
	for _, f := range files {
		if strings.TrimSuffix(filepath.Base(f), ".cfg.gz") < cut {
			if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	return nil
}

// LatestConfig is sw's newest kept copy; nil when it has none.
func LatestConfig(dir, sw string) *ConfigCopy {
	files, _ := filepath.Glob(filepath.Join(dir, ConfigDir, safeName(sw), "*.cfg.gz"))
	sort.Strings(files)
	for k := len(files) - 1; k >= 0; k-- {
		if c, err := readConfig(files[k]); err == nil {
			return c
		}
	}
	return nil
}

// readConfig reads one saved copy.
func readConfig(p string) (*ConfigCopy, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	b, err := io.ReadAll(io.LimitReader(zr, 64<<20))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	c := &ConfigCopy{Switch: zr.Name, Fabric: strings.TrimPrefix(zr.Comment, "fabric="), At: zr.ModTime.UTC(), Text: string(b)}
	if c.Switch == "" {
		c.Switch = filepath.Base(filepath.Dir(p))
	}
	if c.At.IsZero() {
		c.At, _ = time.Parse(time.DateOnly, strings.TrimSuffix(filepath.Base(p), ".cfg.gz"))
	}
	return c, nil
}

// LoadConfigs reads every kept copy under dir, per switch, oldest first. A
// missing dir is not an error; an unreadable copy is skipped.
func LoadConfigs(dir string) ([]*ConfigHistory, error) {
	files, err := filepath.Glob(filepath.Join(dir, ConfigDir, "*", "*.cfg.gz"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	by := map[string]*ConfigHistory{}
	var out []*ConfigHistory
	for _, f := range files {
		c, err := readConfig(f)
		if err != nil {
			continue
		}
		h := by[c.Switch]
		if h == nil {
			h = &ConfigHistory{Switch: c.Switch}
			by[c.Switch] = h
			out = append(out, h)
		}
		if c.Fabric != "" {
			h.Fabric = c.Fabric
		}
		h.Copies = append(h.Copies, c)
	}
	for _, h := range out {
		sort.Slice(h.Copies, func(i, j int) bool { return h.Copies[i].At.Before(h.Copies[j].At) })
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Switch < out[j].Switch })
	return out, nil
}

// ConfigsKey identifies the newest copy of each switch, so a new day's copy
// triggers a topology rebuild.
func ConfigsKey(hs []*ConfigHistory) string {
	var b strings.Builder
	for _, h := range hs {
		if n := len(h.Copies); n > 0 {
			fmt.Fprintf(&b, "cfg/%s:%s:%d;", h.Switch, h.Copies[n-1].Day(), len(h.Copies[n-1].Text))
		}
	}
	return b.String()
}

// lines splits a config into lines (no empty trailing line).
func lines(text string) []string {
	if text == "" {
		return nil
	}
	var out []string
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(make([]byte, 64*1024), 4<<20)
	for sc.Scan() {
		out = append(out, sc.Text())
	}
	return out
}

// parents gives each line its section: the line itself when it is not
// indented, else the nearest earlier line that is not.
func parents(ls []string) []string {
	out := make([]string, len(ls))
	cur := ""
	for i, l := range ls {
		if !strings.HasPrefix(l, " ") {
			cur = l
		}
		out[i] = cur
	}
	return out
}

var (
	wwnInRe = regexp.MustCompile(`(?i)\b([0-9a-f]{2}:){7}[0-9a-f]{2}\b`)
	ipRe    = regexp.MustCompile(`\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}(/\d+)?\b`)
	vsanRe  = regexp.MustCompile(`(?i)\bvsan (\d+)(-\d+)?\b`)
	// vsanNameRe: a VSAN name in the vsan database ("vsan 10 name VSAN_A_PROD").
	vsanNameRe = regexp.MustCompile(`(?i)^(vsan <n> name )("[^"]*"|\S+)`)
)
