package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/auth"
	"github.com/peleg2312/sanset/internal/config"
)

// The Sign-in section of the Settings screen. Saving needs a working test
// sign-in, in the same form, by a member of the new admin group, so a save
// can never lock the admins out. The test password is used for one bind and
// dropped: it is never stored or logged.

// authView is the Sign-in section as the screen shows it.
type authView struct {
	config.AuthOverlay
	On      bool   `json:"on"`       // sign-in is on now
	CanEdit bool   `json:"can_edit"` // this caller may change it
	Why     string `json:"why,omitempty"`
}

// authIn is what the screen sends: the fields and one test sign-in.
type authIn struct {
	config.AuthOverlay
	TestUser     string `json:"test_user"`
	TestPassword string `json:"test_password"`
}

func toAuthView(a config.Auth) authView {
	// The screen edits every group in groups/admin_groups; group and
	// admin_group carry the first, for older screens.
	gs, as := a.AllowedGroups(), a.AdminGroupList()
	v := authView{AuthOverlay: config.AuthOverlay{LDAPURLs: a.LDAPURLs, Domain: a.Domain, Group: authFirst(gs), AdminGroup: authFirst(as),
		Groups: strsOrEmpty(gs), AdminGroups: strsOrEmpty(as), NetBIOS: a.NetBIOS, BaseDN: a.BaseDN, StartTLS: a.StartTLS, CAFile: a.CAFile, Insecure: a.InsecureSkipVerify, Plain: a.AllowPlainLDAP}, On: a.Enabled()}
	if v.LDAPURLs == nil {
		v.LDAPURLs = []string{}
	}
	return v
}

// normAuth cleans the fields and says what changed ("" = nothing).
func normAuth(in config.AuthOverlay, before config.Auth) (config.AuthOverlay, string, error) {
	// groups/admin_groups hold every group (group/admin_group, when sent,
	// is one of them or an older screen's only one). Stored as the first in
	// group and the rest in groups, so an older api pod still reads one.
	gs, as := config.GroupList(in.Group, in.Groups), config.GroupList(in.AdminGroup, in.AdminGroups)
	if len(in.Groups) > 0 {
		gs = config.GroupList("", in.Groups)
	}
	if len(in.AdminGroups) > 0 {
		as = config.GroupList("", in.AdminGroups)
	}
	out := config.AuthOverlay{Domain: strings.TrimSpace(in.Domain), Group: authFirst(gs), Groups: authRest(gs), AdminGroup: authFirst(as), AdminGroups: authRest(as),
		NetBIOS: strings.Trim(strings.TrimSpace(in.NetBIOS), `\`), BaseDN: strings.TrimSpace(in.BaseDN), StartTLS: in.StartTLS, CAFile: strings.TrimSpace(in.CAFile), Insecure: in.Insecure, Plain: in.Plain}
	for _, u := range in.LDAPURLs {
		if u = strings.TrimRight(strings.TrimSpace(u), "/"); u != "" {
			out.LDAPURLs = append(out.LDAPURLs, u)
		}
	}
	switch {
	case len(out.LDAPURLs) == 0:
		return out, "", errors.New("sign-in: add at least one LDAP URL (sign-in cannot be turned off here)")
	case out.Domain == "":
		return out, "", errors.New("sign-in: domain is required (e.g. corp.local)")
	case out.Group == "":
		return out, "", errors.New("sign-in: allowed group is required")
	case out.AdminGroup == "":
		return out, "", errors.New("sign-in: admin group is required, or nobody could change settings")
	}
	if slices.Equal(out.LDAPURLs, before.LDAPURLs) && out.Domain == before.Domain && slices.Equal(gs, before.AllowedGroups()) &&
		slices.Equal(as, before.AdminGroupList()) && out.NetBIOS == before.NetBIOS &&
		out.BaseDN == before.BaseDN && out.StartTLS == before.StartTLS && out.CAFile == before.CAFile &&
		out.Insecure == before.InsecureSkipVerify && out.Plain == before.AllowPlainLDAP {
		return out, "", nil
	}
	return out, fmt.Sprintf("Sign-in: %s, groups %s, admins %s", strings.Join(out.LDAPURLs, ", "), strings.Join(gs, "; "), strings.Join(as, "; ")), nil
}

func authFirst(l []string) string {
	if len(l) == 0 {
		return ""
	}
	return l[0]
}

func authRest(l []string) []string {
	if len(l) < 2 {
		return nil
	}
	return l[1:]
}

func strsOrEmpty(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}

// signInFailDelay slows down guessing through the test (a var for tests).
var signInFailDelay = time.Second

// signInTests limits wrong-password test sign-ins in this process: one per
// 30 minutes. The site's AD locks an account after 5 wrong passwords, and
// sign-in itself may use up to one per api replica in the same time.
type signInTests struct {
	mu    sync.Mutex
	fails []time.Time
}

func (t *signInTests) blocked(fail bool) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	t.fails = slices.DeleteFunc(t.fails, func(x time.Time) bool { return now.Sub(x) > 30*time.Minute })
	if fail {
		t.fails = append(t.fails, now)
	}
	return len(t.fails) >= 1
}

// testSignIn binds as user with the new settings and checks both groups.
// It returns the user's name, or an error the screen can show.
func (s *Server) testSignIn(r *http.Request, a config.Auth, user, password string) (string, error) {
	ctx := r.Context()
	sc := s.Settings
	if sc.Demo {
		if strings.TrimSpace(user) == "" || password == "" {
			return "", errors.New("Test sign-in: type a username and password")
		}
		return auth.Username(user), nil
	}
	if !auth.Sendable(user, password) {
		return "", errors.New("Test sign-in failed: wrong username or password (type both).")
	}
	if sc.tests.blocked(false) {
		return "", errors.New("A test sign-in failed in the last 30 minutes. Wait before trying again, so AD does not lock the account.")
	}
	// The same per-user count as sign-in on this pod: a wrong password at
	// sign-in and another in the test would otherwise reach AD twice per pod.
	undo := func() {}
	if s.Auth != nil {
		ok, u := s.Auth.Attempt(user, s.Auth.ClientIP(r))
		if !ok {
			return "", errors.New("Too many wrong passwords for this user in the last 30 minutes. Wait, so AD does not lock the account.")
		}
		undo = u
	}
	fail := func(err error) (string, error) {
		sc.tests.blocked(true)
		time.Sleep(signInFailDelay)
		return "", err
	}
	l, err := auth.NewLDAP(a)
	if err != nil {
		undo()
		return "", fmt.Errorf("Test sign-in: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	name, admin, err := l.CheckRoles(ctx, user, password)
	if !errors.Is(err, auth.ErrBadCredentials) {
		undo() // not a wrong password: AD counted nothing
	}
	u := auth.Username(user)
	switch {
	case errors.Is(err, auth.ErrBadCredentials):
		slog.Info("settings: test sign-in refused", "user", u)
		return fail(fmt.Errorf("Test sign-in failed: wrong username or password. Wait 30 minutes before the next try, so AD does not lock the account."))
	case errors.Is(err, auth.ErrNotInGroup):
		// The password was right: AD counted no failure.
		slog.Info("settings: test sign-in not in group", "user", u)
		return "", fmt.Errorf("Test sign-in failed: %s is not in %s.", u, authOrList(a.AllowedGroups()))
	case err != nil:
		slog.Warn("settings: test sign-in failed", "user", u, "err", err)
		return "", fmt.Errorf("Test sign-in failed: %v", err)
	case !admin:
		slog.Info("settings: test sign-in not admin", "user", u)
		return "", fmt.Errorf("%s signed in but is not in %s. Saving would lock admins out.", u, authOrList(a.AdminGroupList()))
	}
	slog.Info("settings: test sign-in ok", "user", u)
	return name, nil
}

// canEditAuth: who may change sign-in. Until sign-in is on, anyone who may
// open Settings may set it (the test proves they are an AD admin).
func (s *Server) canEditAuth(r *http.Request, on bool) (bool, string, string) {
	can, why, user := s.canEditSettings(r)
	// Sign-in running on this pod counts as on, even if the config read
	// here says otherwise (a rejected change keeps the running sign-in).
	on = on || (s.Auth != nil && s.Auth.On())
	if can || on || s.Settings.Editors == config.EditorsNobody {
		return can, why, user
	}
	return true, "", user
}

// authCandidate applies the screen's sign-in fields to the overlay ov and
// returns the effective config.
func authCandidate(base *config.Config, ov *config.Overlay, in config.AuthOverlay) (*config.Config, string, error) {
	a, what, err := normAuth(in, ov.Apply(base).API.Auth)
	if err != nil {
		return nil, "", err
	}
	ov.Auth = &a
	if err := config.CheckOverlay(base, ov); err != nil {
		return nil, "", err
	}
	eff, err := config.Effective(ov.Apply(base))
	if err != nil {
		return nil, "", err
	}
	return eff, what, nil
}

// testAuth runs the test sign-in without saving (the screen's Test button).
func (s *Server) testAuth(w http.ResponseWriter, r *http.Request) {
	if s.Settings == nil {
		writeErr(w, http.StatusNotFound, errors.New("the Settings screen is off in this build"))
		return
	}
	_, in, ok := decodeAuthIn(w, r)
	if !ok {
		return
	}
	base, ov, _, err := s.readSettings(r.Context())
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	if can, why, _ := s.canEditAuth(r, ov.Apply(base).API.Auth.Enabled()); !can {
		writeErr(w, http.StatusForbidden, errors.New(why))
		return
	}
	eff, _, err := authCandidate(base, ov, in.AuthOverlay)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	name, err := s.testSignIn(r, eff.API.Auth, in.TestUser, in.TestPassword)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, map[string]string{"user": auth.Username(in.TestUser), "name": name})
}

// putAuth saves the Sign-in section after a test sign-in by a new admin.
// Sign-in applies live; sessions already issued stay valid until they end.
func (s *Server) putAuth(w http.ResponseWriter, r *http.Request) {
	sc := s.Settings
	if r.Method == http.MethodDelete {
		writeErr(w, http.StatusBadRequest, errors.New("sign-in cannot go back to config.yaml here; change the fields and test instead"))
		return
	}
	ver0, in, ok := decodeAuthIn(w, r)
	if !ok {
		return
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	base, ov, ver, err := s.readSettings(r.Context())
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	can, why, user := s.canEditAuth(r, ov.Apply(base).API.Auth.Enabled())
	if !can {
		writeErr(w, http.StatusForbidden, errors.New(why))
		return
	}
	if ver0 != ver {
		writeErr(w, http.StatusConflict, ErrSettingsConflict)
		return
	}
	eff, what, err := authCandidate(base, ov, in.AuthOverlay)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if what == "" {
		base, ov, ver, _ = s.readSettings(r.Context())
		writeJSON(w, s.settingsView(r, base, ov, ver))
		return
	}
	if _, err := s.testSignIn(r, eff.API.Auth, in.TestUser, in.TestPassword); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if user == "anonymous" {
		user = auth.Username(in.TestUser)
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
	slog.Info("settings changed", "user", user, "section", "auth", "what", what, "where", sc.Store.Where())
	if sc.Apply != nil {
		sc.Apply(eff)
	}
	writeJSON(w, s.settingsView(r, base, ov, nv))
}

func decodeAuthIn(w http.ResponseWriter, r *http.Request) (string, authIn, bool) {
	var body struct {
		Version string `json:"version"`
		Value   authIn `json:"value"`
	}
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		writeErr(w, http.StatusUnsupportedMediaType, errors.New("send JSON"))
		return "", authIn{}, false
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	d.DisallowUnknownFields()
	if err := d.Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, errors.New("bad request"))
		return "", authIn{}, false
	}
	return body.Version, body.Value, true
}

// orList is "A", "A or B", "A, B or C".
func authOrList(l []string) string {
	if len(l) < 2 {
		return authFirst(l)
	}
	return strings.Join(l[:len(l)-1], ", ") + " or " + l[len(l)-1]
}
