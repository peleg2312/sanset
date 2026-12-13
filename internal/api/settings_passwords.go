package api

// Typed source passwords (docs/settings.md "Passwords typed on the screen"):
// an admin types a source's password on Settings > Sources; SANset writes it
// as one key of the credentials Secret (default sanset-credentials, which
// the collector mounts at secrets_dir) and points the source's password_file
// (or token_file) at it. The password is never sent back, never logged and
// never kept in the settings overlay: the overlay holds only the file path.
// The api may only PATCH that Secret (no get): it cannot read the passwords.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/sources/aria"
	"github.com/peleg2312/sanset/internal/sources/kupapi"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ocp"
	"github.com/peleg2312/sanset/internal/sources/ontaprest"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/sources/ucs"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
	"github.com/peleg2312/sanset/internal/sources/vast"
	"github.com/peleg2312/sanset/internal/sources/vcenter"
)

// CredStore writes (and removes) keys of the credentials Secret, which
// every collector pod sees as files under secrets_dir.
type CredStore interface {
	// Put sets the keys (value "" removes the key) in one change.
	Put(ctx context.Context, keys map[string]string) error
	Where() string
}

// SecretCredStore patches keys of one Secret through the Kubernetes API.
// The api's Role may patch that Secret only (no get or list), so it never
// reads a password back. The kubelet refreshes the mounted files within
// about a minute.
type SecretCredStore struct{ cm *ConfigMapStore }

// InClusterCredSecret builds the store for Secret name in the pod's namespace.
func InClusterCredSecret(namespace, name string) (*SecretCredStore, error) {
	cm, err := InClusterConfigMap(namespace, name, "")
	if err != nil {
		return nil, err
	}
	return &SecretCredStore{cm: cm}, nil
}

func (s *SecretCredStore) Where() string { return "Secret " + s.cm.Namespace + "/" + s.cm.Name }

func (s *SecretCredStore) Put(ctx context.Context, keys map[string]string) error {
	data := map[string]any{}
	for k, v := range keys {
		if v == "" {
			data[k] = nil // merge patch: remove the key
		} else {
			data[k] = base64.StdEncoding.EncodeToString([]byte(v))
		}
	}
	body, _ := json.Marshal(map[string]any{"data": data})
	tok, err := s.cm.Token()
	if err != nil {
		return err
	}
	u := s.cm.APIServer + "/api/v1/namespaces/" + url.PathEscape(s.cm.Namespace) + "/secrets/" + url.PathEscape(s.cm.Name)
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, u, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/merge-patch+json")
	resp, err := s.cm.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20)) // the answer echoes the Secret: never read or logged
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return fmt.Errorf("Secret %s/%s does not exist: create it (kubectl -n %s create secret generic %s) or set credentials.existingSecret", s.cm.Namespace, s.cm.Name, s.cm.Namespace, s.cm.Name)
	case resp.StatusCode == http.StatusForbidden:
		return fmt.Errorf("Secret %s/%s: the api may not change it (helm upgrade with credentials.typedPasswords: true gives it that right)", s.cm.Namespace, s.cm.Name)
	case resp.StatusCode/100 != 2:
		return fmt.Errorf("Secret %s/%s: %s", s.cm.Namespace, s.cm.Name, resp.Status)
	}
	return nil
}

// FileCredStore writes the files straight into the secrets folder (one
// process, no Kubernetes).
type FileCredStore struct{ Dir string }

func (f *FileCredStore) Where() string { return "folder " + f.Dir }

func (f *FileCredStore) Put(_ context.Context, keys map[string]string) error {
	if err := os.MkdirAll(f.Dir, 0o700); err != nil {
		return err
	}
	for k, v := range keys {
		p := filepath.Join(f.Dir, k)
		if v == "" {
			if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			continue
		}
		tmp := p + ".tmp"
		if err := os.WriteFile(tmp, []byte(v+"\n"), 0o600); err != nil {
			return err
		}
		if err := os.Rename(tmp, p); err != nil {
			return err
		}
	}
	return nil
}

// MemCredStore keeps nothing: the browser demo (no Secret, no files).
type MemCredStore struct {
	mu   sync.Mutex
	Keys map[string]bool // which keys were set (never the values)
}

func (m *MemCredStore) Where() string { return "this browser tab (demo: nothing is kept)" }

func (m *MemCredStore) Put(_ context.Context, keys map[string]string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Keys == nil {
		m.Keys = map[string]bool{}
	}
	for k, v := range keys {
		m.Keys[k] = v != ""
	}
	return nil
}

// typedPrefix starts every key SANset makes for a typed password; only such
// keys are removed again when their source goes.
const typedPrefix = "src-"

// MaxTypedPassword bounds a typed password or token (an OpenShift token is
// a few KB at most).
const MaxTypedPassword = 16 << 10

// checkTyped refuses what cannot be a password in a file: line breaks
// (Password() keeps one line) and oversize input.
func checkTyped(name, pw string) error {
	switch {
	case len(pw) > MaxTypedPassword:
		return fmt.Errorf("source %q: the password is longer than %d characters", name, MaxTypedPassword)
	case strings.ContainsAny(pw, "\r\n"):
		return fmt.Errorf("source %q: the password has a line break; type it on one line", name)
	case strings.TrimSpace(pw) == "":
		return fmt.Errorf("source %q: the password is empty", name)
	}
	return nil
}

// secretKeyOf makes a Secret key from a source name: [-._a-z0-9], src- first.
func secretKeyOf(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '.', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	k := strings.Trim(b.String(), "-.")
	if k == "" {
		k = "source"
	}
	if len(k) > 200 {
		k = k[:200]
	}
	return typedPrefix + k
}

func validKey(k string) bool {
	if k == "" || k == "." || k == ".." || len(k) > 253 {
		return false
	}
	for _, r := range k {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '.' || r == '_') {
			return false
		}
	}
	return true
}

// secretField says which file field holds the typed secret: token_file for
// kuparashit and for a VAST source signing in with an API token file,
// password_file otherwise (also an OpenShift token).
func secretField(si *SourceSetting) *string {
	if si.Type == config.TypeKuparashit || (si.Type == config.TypeVAST && si.TokenFile != "") {
		return &si.TokenFile
	}
	return &si.PasswordFile
}

// typedPasswords is what one save writes to the Secret.
type typedPasswords struct {
	put   map[string]string // key -> password
	names []string          // sources whose password was typed
}

// takePasswords moves typed passwords out of a sources save: each source with
// one gets a key of the credentials Secret (its own src- key, or the key its
// file already names when no other source shares it) and its password_file
// (token_file) set to that key under secrets_dir. v is rewritten without the
// passwords, so nothing typed reaches the overlay or its history.
func (s *Server) takePasswords(v *json.RawMessage, before *config.Config) (*typedPasswords, error) {
	var in []SourceSetting
	if err := json.Unmarshal(*v, &in); err != nil {
		return nil, nil // setSection reports it
	}
	if !slices.ContainsFunc(in, func(si SourceSetting) bool { return si.Password != "" }) {
		return nil, nil
	}
	if s.Settings.Creds == nil {
		return nil, errors.New("typing a password needs the credentials Secret: set credentials.typedPasswords: true in the Helm values (or set password_file to a key you add to the Secret yourself)")
	}
	dir := cmp.Or(before.API.Settings.SecretsDir, "/etc/sanset/secrets")
	// Files the sources use after this save, by source name (with config.yaml's).
	users := map[string][]string{}
	for _, si := range in {
		if f := *secretField(&si); f != "" {
			users[filepath.Clean(f)] = append(users[filepath.Clean(f)], strings.TrimSpace(si.Name))
		}
	}
	for _, b := range before.Sources {
		if !slices.ContainsFunc(in, func(si SourceSetting) bool { return strings.TrimSpace(si.Name) == b.Name || si.Was == b.Name }) {
			for _, f := range []string{b.PasswordFile, b.TokenFile} {
				if f != "" {
					users[filepath.Clean(f)] = append(users[filepath.Clean(f)], b.Name)
				}
			}
		}
	}
	tp := &typedPasswords{put: map[string]string{}}
	taken := map[string]bool{}
	for i := range in {
		si := &in[i]
		if si.Password == "" {
			continue
		}
		name := strings.TrimSpace(si.Name)
		if err := checkTyped(name, si.Password); err != nil {
			return nil, err
		}
		field := secretField(si)
		key := ""
		if cur := filepath.Clean(*field); *field != "" && filepath.Dir(cur) == filepath.Clean(dir) && validKey(filepath.Base(cur)) &&
			len(users[cur]) == 1 && !taken[filepath.Base(cur)] {
			key = filepath.Base(cur) // its own key already: replace the password in place
		} else {
			key = secretKeyOf(name)
			for n := 2; taken[key] || len(users[filepath.Join(dir, key)]) > 0; n++ {
				key = fmt.Sprintf("%s-%d", secretKeyOf(name), n)
			}
		}
		taken[key] = true
		*field = filepath.Join(dir, key)
		si.PasswordEnv = ""
		if si.Type == config.TypeKuparashit || si.Type == config.TypeVAST {
			si.TokenEnv = ""
		}
		tp.put[key] = si.Password
		tp.names = append(tp.names, name)
		si.Password = ""
	}
	b, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	*v = b
	return tp, nil
}

// what is the history line for the typed passwords (names only).
func (tp *typedPasswords) what() string {
	if tp == nil || len(tp.names) == 0 {
		return ""
	}
	return "Password typed for " + strings.Join(tp.names, ", ")
}

// orphanKeys: keys SANset made for typed passwords (src-...) that no source
// uses any more after a save: removed from the Secret.
func orphanKeys(dir string, before, after []config.Source, base []config.Source) map[string]string {
	used := map[string]bool{}
	for _, list := range [][]config.Source{after, base} {
		for _, s := range list {
			for _, f := range []string{s.PasswordFile, s.TokenFile} {
				used[filepath.Clean(f)] = true
			}
		}
	}
	out := map[string]string{}
	for _, s := range before {
		for _, f := range []string{s.PasswordFile, s.TokenFile} {
			c := filepath.Clean(f)
			if f != "" && filepath.Dir(c) == filepath.Clean(dir) && strings.HasPrefix(filepath.Base(c), typedPrefix) && !used[c] {
				out[filepath.Base(c)] = ""
			}
		}
	}
	return out
}

// dropOrphans removes the src- keys a sources save left unused (best effort:
// a key left behind does no harm).
func (s *Server) dropOrphans(ctx context.Context, before, after *config.Config, base *config.Config) {
	if s.Settings.Creds == nil || before == nil || after == nil {
		return
	}
	dir := cmp.Or(base.API.Settings.SecretsDir, "/etc/sanset/secrets")
	keys := orphanKeys(dir, before.Sources, after.Sources, base.Sources)
	if len(keys) == 0 {
		return
	}
	if err := s.Settings.Creds.Put(ctx, keys); err != nil {
		slog.Warn("settings: could not remove unused password keys", "keys", slices.Sorted(maps.Keys(keys)), "err", err)
		return
	}
	slog.Info("settings: removed unused password keys", "keys", slices.Sorted(maps.Keys(keys)), "where", s.Settings.Creds.Where())
}

// ---------- Test ----------

// SourceTestTimeout bounds one Test on Settings > Sources.
var SourceTestTimeout = 45 * time.Second

// signInFunc signs in to one source once (tests swap it).
var signInFunc = signIn

// signIn makes one light, read-only sign-in to src and says what answered.
func signIn(ctx context.Context, src config.Source) (string, error) {
	switch src.Type {
	case config.TypeAria:
		c, err := aria.New(src, nil)
		if err != nil {
			return "", err
		}
		if err := c.Login(ctx); err != nil {
			return "", err
		}
		c.Logout(ctx)
		return "Aria signed in", nil
	case config.TypeUnisphere:
		c, err := unisphere.New(src, nil)
		if err != nil {
			return "", err
		}
		v, err := c.GetVersion(ctx)
		if err != nil {
			return "", err
		}
		return "Unisphere " + v.Version, nil
	case config.TypeMDS:
		c, err := mds.New(src, nil)
		if err != nil {
			return "", err
		}
		if _, err := c.Show(ctx, "show clock"); err != nil {
			return "", err
		}
		return "NX-API answered", nil
	case config.TypePowerFlex:
		c, err := powerflex.New(src, nil)
		if err != nil {
			return "", err
		}
		if err := c.Login(ctx); err != nil {
			return "", err
		}
		return "PowerFlex gateway signed in", nil
	case config.TypeUCS:
		c, err := ucs.New(src, nil)
		if err != nil {
			return "", err
		}
		ses, err := c.Login(ctx)
		if err != nil {
			return "", err
		}
		ses.Close(ctx)
		return "UCS signed in", nil
	case config.TypeOCP:
		c, err := ocp.New(src, nil)
		if err != nil {
			return "", err
		}
		return c.SignIn(ctx)
	case config.TypeKuparashit:
		c, err := kupapi.New(src, nil)
		if err != nil {
			return "", err
		}
		return c.SignIn(ctx)
	case config.TypeVAST:
		c, err := vast.New(src, nil)
		if err != nil {
			return "", err
		}
		return c.SignIn(ctx)
	case config.TypeVCenter:
		c, err := vcenter.New(src, nil)
		if err != nil {
			return "", err
		}
		return c.SignIn(ctx)
	case config.TypeONTAPRest:
		d, err := ontaprest.Detect(ctx, src, nil)
		if err != nil {
			return "", err
		}
		return strings.Join(slices.DeleteFunc([]string{ontaprest.KindName(d.Kind), d.Version, "(" + d.Why + ")"}, func(p string) bool { return p == "" }), " "), nil
	}
	return "", fmt.Errorf("no test for type %q", src.Type)
}

// testSource signs in once to the source as the form shows it, with the
// password typed (used for this test only, from a private temporary file
// removed at once) or the one it has.
func (s *Server) testSource(w http.ResponseWriter, r *http.Request) {
	sc := s.Settings
	if sc == nil {
		writeErr(w, http.StatusNotFound, errors.New("the Settings screen is off in this build"))
		return
	}
	can, why, user := s.canEditSettings(r)
	if !can {
		writeErr(w, http.StatusForbidden, errors.New(why))
		return
	}
	var in struct {
		Source   SourceSetting `json:"source"`
		Password string        `json:"password"` // optional, this test only
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("bad request: %w", err))
		return
	}
	si := in.Source
	pw := cmp.Or(in.Password, si.Password)
	si.Password = ""
	if pw != "" {
		if err := checkTyped(si.Name, pw); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
	}
	base, ov, _, err := s.readSettings(r.Context())
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	cur := ov.Apply(base)
	var prev *config.Source
	idx := -1
	for i := range cur.Sources {
		if n := cur.Sources[i].Name; n == cmp.Or(si.Was, si.Name) {
			prev, idx = &cur.Sources[i], i
		}
	}
	var tmp string
	if pw != "" {
		d, err := os.MkdirTemp("", "sanset-test-")
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		tmp = d
		defer os.RemoveAll(d)
		f := filepath.Join(d, "pw")
		if err := os.WriteFile(f, []byte(pw), 0o600); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		*secretField(&si) = f
		si.PasswordEnv = ""
		if si.Type == config.TypeKuparashit || si.Type == config.TypeVAST {
			si.TokenEnv = ""
		}
	}
	src, err := fromSetting(si, prev)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if pw == "" {
		// The saved password: only one the screen may name (secrets_dir or config.yaml's).
		if err := config.CheckOverlay(base, &config.Overlay{Sources: &[]config.Source{src}}); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
	}
	cfg := *cur
	cfg.Sources = slices.Clone(cur.Sources)
	if idx >= 0 {
		cfg.Sources[idx] = src
	} else {
		cfg.Sources = append(cfg.Sources, src)
		idx = len(cfg.Sources) - 1
	}
	eff, err := config.Effective(&cfg)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	src = eff.Sources[idx]
	if sc.Demo {
		writeJSON(w, map[string]any{"ok": true, "detail": "Demo: nothing was sent. On site SANset signs in once to " + src.URL + " and says what answered."})
		return
	}
	if pw == "" && !secretReadable(src) {
		writeJSON(w, map[string]any{"ok": false, "detail": "The saved password is read by the collector only, not by this page. Type the password to test it, or see the Sources page a few minutes after saving."})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), SourceTestTimeout)
	defer cancel()
	what, err := signInFunc(ctx, src)
	slog.Info("source sign-in test", "user", user, "source", src.Name, "type", src.Type, "url", src.URL, "typed", tmp != "", "ok", err == nil)
	if err != nil {
		detail := httpx.ErrDetail(err)
		if tmp != "" {
			detail = strings.ReplaceAll(detail, tmp, "(typed)")
		}
		writeJSON(w, map[string]any{"ok": false, "detail": detail})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "detail": what})
}

// secretReadable: this process can read the source's password or token.
func secretReadable(src config.Source) bool {
	var err error
	if src.Type == config.TypeKuparashit || src.TokenFile != "" {
		_, err = src.Token()
	} else if src.Username == "" && src.PasswordFile == "" && src.PasswordEnv == "" {
		return true // no secret (an open API)
	} else {
		_, err = src.Password()
	}
	return err == nil
}
