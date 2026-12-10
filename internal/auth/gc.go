package auth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"time"

	"github.com/go-ldap/ldap/v3"
)

// Multi-domain forests (api.auth.gc_urls). With one domain none of this runs.
//
// A DC answers only for its own domain, and the chain rule (memberOf:1941:=)
// does not follow a group of another domain. The Global Catalog holds every
// user and group of the forest (partial attributes), so an account or group
// that is not under base_dn is looked up there, and membership is decided by
// the user's token SIDs (tokenGroups / tokenGroupsGlobalAndUniversal), which
// AD computes across domains, against the group's objectSid.
//
// What is a guess here (no multi-domain AD to test on): that tokenGroups is
// returned by a GC for a user of another domain (the *GlobalAndUniversal
// attribute is documented for GCs, so both are asked and merged), and that
// "NETBIOS\user" of another domain is the first DC= label of that domain's DN.

var (
	// errNoAccount: the account is not under base_dn (no GC: not in the group).
	errNoAccount = errors.New("auth: account not under base_dn")
	// errTryGC: ask the Global Catalog (the account or group is not under base_dn).
	errTryGC = errors.New("auth: ask the global catalog")
)

// tryGC is errTryGC that keeps the answer to give when no Global Catalog can
// be found (a one-domain site: unchanged behaviour).
type tryGC struct {
	orig    error
	account bool // the account (not the group) was not under base_dn
}

func (t tryGC) Error() string        { return errTryGC.Error() }
func (t tryGC) Is(target error) bool { return target == errTryGC }

// withoutGC is the answer of the domain's DC when there is no Global Catalog to ask.
func withoutGC(err error) error {
	if err == nil {
		return nil
	}
	var t tryGC
	if errors.As(err, &t) {
		return t.orig
	}
	return err
}

// login parses a typed name. DOMAIN\user of a domain other than
// api.auth.domain (first label or full name) binds as typed (AD accepts the
// NetBIOS form of any domain of the forest) and finds the account in that
// domain through the Global Catalog (configured, or found by gcDiscover).
func (l *LDAP) login(in string) (login, bool) {
	lg, ok := parseLogin(in, l.cfg.Domain)
	if !ok {
		return lg, ok
	}
	u := strings.TrimSpace(in)
	nb := l.netBIOS()
	if i := strings.LastIndex(u, `\`); i > 0 && !strings.Contains(u, "@") {
		dom := strings.TrimSpace(u[:i])
		first, _, _ := strings.Cut(l.cfg.Domain, ".")
		if nb != "" && strings.EqualFold(dom, nb) {
			// This domain's own short name: bind as typed, the account is under base_dn.
			lg.bind = dom + `\` + strings.TrimSpace(u[i+1:])
		} else if dom != "" && !strings.EqualFold(dom, first) && !strings.EqualFold(dom, l.cfg.Domain) && !strings.ContainsAny(dom, "()*/,=+<>;\"\x00") {
			lg.bind = dom + `\` + strings.TrimSpace(u[i+1:])
			lg.netbios = dom
		}
	} else if nb != "" && !strings.Contains(u, "@") && !strings.Contains(u, `\`) {
		// A plain username binds as SHORTDOMAIN\user, the form AD always
		// takes, also where user@domain is not the account's UPN.
		lg.bind = nb + `\` + u
	}
	return lg, ok
}

// netBIOS is this domain's short name (CORP in CORP\user): api.auth.netbios_domain,
// else the name learned from AD at an earlier sign-in on this pod.
func (l *LDAP) netBIOS() string {
	if n := strings.TrimSpace(l.cfg.NetBIOS); n != "" {
		return n
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.learnedNB
}

// learnNetBIOS reads this domain's short name from AD on a bound connection
// (the crossRef of base_dn's domain in the configuration partition), once
// per pod, so that later sign-ins with a plain username bind as CORP\user.
// Failures are only logged: user@domain stays the bind name.
func (l *LDAP) learnNetBIOS(c conn) {
	if strings.TrimSpace(l.cfg.NetBIOS) != "" {
		return
	}
	l.mu.Lock()
	done := l.learnedNB != "" || l.learnTried
	l.learnTried = true
	l.mu.Unlock()
	if done {
		return
	}
	res, err := c.Search(ldap.NewSearchRequest("", ldap.ScopeBaseObject, ldap.NeverDerefAliases, 1, 10, false,
		"(objectClass=*)", []string{"configurationNamingContext", "defaultNamingContext"}, nil))
	if err != nil || len(res.Entries) != 1 {
		slog.Debug("auth: no rootDSE for the domain's short name", "err", err)
		return
	}
	cfgNC := res.Entries[0].GetAttributeValue("configurationNamingContext")
	nc := domainPart(l.cfg.BaseDN)
	if nc == "" {
		nc = res.Entries[0].GetAttributeValue("defaultNamingContext")
	}
	if cfgNC == "" || nc == "" {
		return
	}
	res, err = c.Search(ldap.NewSearchRequest("CN=Partitions,"+cfgNC, ldap.ScopeSingleLevel, ldap.NeverDerefAliases, 2, 10, false,
		"(&(objectClass=crossRef)(nCName="+ldap.EscapeFilter(nc)+"))", []string{"nETBIOSName"}, nil))
	if err != nil || len(res.Entries) != 1 {
		slog.Debug("auth: domain's short name not found", "err", err)
		return
	}
	if n := strings.TrimSpace(res.Entries[0].GetAttributeValue("nETBIOSName")); n != "" {
		l.mu.Lock()
		l.learnedNB = n
		l.mu.Unlock()
		slog.Info("auth: learned the domain's short name; plain usernames now bind as "+n+`\user`+" (set api.auth.netbios_domain to have it from the start)", "netbios", n)
	}
}

// domainPart is the DC=...,DC=... tail of a DN.
func domainPart(dn string) string {
	parts := strings.Split(dn, ",")
	for i, p := range parts {
		if k, _, _ := strings.Cut(strings.TrimSpace(p), "="); strings.EqualFold(k, "DC") {
			for j := range parts[i:] {
				parts[i+j] = strings.TrimSpace(parts[i+j])
			}
			return strings.Join(parts[i:], ",")
		}
	}
	return ""
}

// withGC folds the Global Catalog answer into the answer of the domain's DC:
// asked when the account or group is not under base_dn, when the user is
// not in the group there, or when the admin group did not say yes.
func (l *LDAP) withGC(ctx context.Context, urls []string, lg login, password, username, name string, admin bool, err error) (string, bool, error) {
	need := errors.Is(err, errTryGC) || errors.Is(err, ErrNotInGroup) || (err == nil && !admin && len(l.cfg.AdminGroupList()) > 0)
	if !need {
		return name, admin, err
	}
	n2, a2, err2 := l.gcRoles(ctx, urls, lg, password, username)
	switch {
	case err == nil:
		if err2 != nil {
			slog.Warn("auth: global catalog admin check failed; keeping the domain controller's answer", "err", err2)
			return name, admin, nil
		}
		return name, admin || a2, nil
	case err2 == nil:
		return n2, a2, nil
	case errors.Is(err, errTryGC):
		return "", false, err2
	}
	if !errors.Is(err2, ErrNotInGroup) {
		slog.Warn("auth: global catalog search failed", "err", err2)
	}
	return "", false, err // not in the group (as the DC said)
}

func (l *LDAP) gcRoles(ctx context.Context, urls []string, lg login, password, username string) (string, bool, error) {
	c, _, err := l.bindTo(ctx, urls, lg.bind, password, nil)
	if err != nil {
		return "", false, err
	}
	defer c.Close()
	acct, err := l.gcAccount(c, lg)
	if err != nil {
		return "", false, err
	}
	if acct == nil {
		return "", false, ErrNotInGroup
	}
	sids, err := gcTokenSIDs(c, acct)
	if err != nil {
		return "", false, err
	}
	// Any one allowed group lets the user in. A group the forest does not
	// have (or has twice) is skipped while another one was checked.
	in, checked := false, false
	var gerr error
	for _, g := range l.cfg.AllowedGroups() {
		ok, err := l.gcMember(c, g, sids, acct)
		if err != nil {
			if gerr == nil || !errors.Is(gerr, ErrGroupNotFound) && !errors.Is(gerr, ErrGroupAmbiguous) {
				gerr = err
			}
			continue
		}
		checked = true
		if ok {
			in = true
			break
		}
	}
	if !in {
		if gerr != nil && (!checked || !errors.Is(gerr, ErrGroupNotFound) && !errors.Is(gerr, ErrGroupAmbiguous)) {
			return "", false, gerr
		}
		if gerr != nil {
			slog.Warn("auth: an allowed group was not found in the global catalog", "err", gerr)
		}
		return "", false, ErrNotInGroup
	}
	admin := false
	for _, g := range l.cfg.AdminGroupList() {
		if a, err := l.gcMember(c, g, sids, acct); err != nil {
			slog.Warn("auth: admin group check in the global catalog failed; signing in without its settings rights", "group", g, "err", err)
		} else if a {
			admin = true
			break
		}
	}
	for _, a := range []string{"displayName", "sAMAccountName"} {
		if n := acct.GetAttributeValue(a); n != "" {
			return n, admin, nil
		}
	}
	return Username(username), admin, nil
}

// gcAccount finds the signed-in account in the forest. The bind name picks it:
// the UPN, else DOMAIN (first DC= label of the DN), else sAMAccountName in the
// default domain. A name that still matches two accounts is refused.
func (l *LDAP) gcAccount(c conn, lg login) (*ldap.Entry, error) {
	res, err := c.Search(ldap.NewSearchRequest("", ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, 10, 10, false,
		fmt.Sprintf("(&(objectClass=user)%s)", lg.filter),
		[]string{"displayName", "sAMAccountName", "userPrincipalName", "memberOf"}, nil))
	if err != nil {
		return nil, fmt.Errorf("auth: global catalog account search: %w", err)
	}
	stages := []func(e *ldap.Entry) bool{
		func(e *ldap.Entry) bool { return strings.EqualFold(e.GetAttributeValue("userPrincipalName"), lg.bind) },
		func(e *ldap.Entry) bool { return lg.netbios != "" && strings.EqualFold(firstDC(e.DN), lg.netbios) },
		func(e *ldap.Entry) bool {
			return lg.netbios == "" && lg.sam != "" && strings.EqualFold(e.GetAttributeValue("sAMAccountName"), lg.sam)
		},
		func(e *ldap.Entry) bool {
			return lg.netbios == "" && strings.HasSuffix(strings.ToLower(e.DN), strings.ToLower(l.cfg.BaseDN))
		},
	}
	for _, ok := range stages {
		var hit []*ldap.Entry
		for _, e := range res.Entries {
			if ok(e) {
				hit = append(hit, e)
			}
		}
		if len(hit) == 1 {
			return hit[0], nil
		}
		if len(hit) > 1 {
			return nil, errAmbiguousAccount
		}
	}
	return nil, nil
}

func firstDC(dn string) string {
	for _, p := range strings.Split(dn, ",") {
		if k, v, ok := strings.Cut(strings.TrimSpace(p), "="); ok && strings.EqualFold(k, "DC") {
			return v
		}
	}
	return ""
}

// gcTokenSIDs is the SIDs of every group the account is in, from its token.
func gcTokenSIDs(c conn, acct *ldap.Entry) ([][]byte, error) {
	res, err := c.Search(ldap.NewSearchRequest(acct.DN, ldap.ScopeBaseObject, ldap.NeverDerefAliases, 1, 10, false,
		"(objectClass=*)", []string{"tokenGroups", "tokenGroupsGlobalAndUniversal"}, nil))
	if err != nil {
		return nil, fmt.Errorf("auth: token groups: %w", err)
	}
	var out [][]byte
	if len(res.Entries) == 1 {
		out = append(out, res.Entries[0].GetRawAttributeValues("tokenGroups")...)
		out = append(out, res.Entries[0].GetRawAttributeValues("tokenGroupsGlobalAndUniversal")...)
	}
	return out, nil
}

// gcMember says whether the account is in group: by its SID in the token, or
// (when the GC gave no token) by memberOf, which a GC keeps for universal groups.
func (l *LDAP) gcMember(c conn, group string, sids [][]byte, acct *ldap.Entry) (bool, error) {
	dn, sid, err := l.gcGroup(c, group)
	if err != nil {
		return false, err
	}
	for _, s := range sids {
		if bytes.Equal(s, sid) {
			return true, nil
		}
	}
	if len(sids) == 0 {
		for _, m := range acct.GetAttributeValues("memberOf") {
			if strings.EqualFold(m, dn) {
				return true, nil
			}
		}
	}
	return false, nil
}

// gcGroup finds the configured group (name or DN) in the forest: its DN and objectSid.
func (l *LDAP) gcGroup(c conn, g string) (string, []byte, error) {
	g = strings.TrimSpace(g)
	var req *ldap.SearchRequest
	if strings.Contains(g, "=") {
		req = ldap.NewSearchRequest(g, ldap.ScopeBaseObject, ldap.NeverDerefAliases, 1, 10, false, "(objectClass=group)", []string{"objectSid"}, nil)
	} else {
		if i := strings.LastIndex(g, `\`); i >= 0 {
			g = strings.TrimSpace(g[i+1:])
		}
		f := ldap.EscapeFilter(g)
		req = ldap.NewSearchRequest("", ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, 2, 10, false,
			fmt.Sprintf("(&(objectClass=group)(|(cn=%s)(sAMAccountName=%s)))", f, f), []string{"objectSid"}, nil)
	}
	res, err := c.Search(req)
	if ldap.IsErrorWithCode(err, ldap.LDAPResultSizeLimitExceeded) {
		return "", nil, fmt.Errorf("%w: %q in the global catalog; set it to its full DN", ErrGroupAmbiguous, g)
	}
	if ldap.IsErrorWithCode(err, ldap.LDAPResultNoSuchObject) {
		return "", nil, fmt.Errorf("%w: %q in the global catalog", ErrGroupNotFound, g)
	}
	if err != nil {
		return "", nil, fmt.Errorf("auth: global catalog group search: %w", err)
	}
	switch len(res.Entries) {
	case 1:
		return res.Entries[0].DN, res.Entries[0].GetRawAttributeValue("objectSid"), nil
	case 0:
		return "", nil, fmt.Errorf("%w: %q in the global catalog; check the name or set its full DN", ErrGroupNotFound, g)
	}
	return "", nil, fmt.Errorf("%w: %q in the global catalog; set it to its full DN", ErrGroupAmbiguous, g)
}

// gcState is what gcDiscover found, kept so a failed sign-in does not dial
// the candidates again every time.
type gcState struct {
	urls  []string
	root  string // rootDomainNamingContext (the forest root), for the log
	until time.Time
}

const (
	gcFoundFor    = time.Hour
	gcNotFoundFor = 5 * time.Minute
)

// GCFound says which Global Catalog sign-in found by itself ("" none yet).
func (l *LDAP) GCFound() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.gc == nil || len(l.gc.urls) == 0 {
		return ""
	}
	return strings.Join(l.gc.urls, ", ") + " (forest " + l.gc.root + ")"
}

// gcDiscover finds the Global Catalog without gc_urls, from the DC that took
// the bind: its rootDSE says the forest root (rootDomainNamingContext), its
// own name (dnsHostName) and whether it is a Global Catalog
// (isGlobalCatalogReady). Candidates are the same hosts as ldap_urls on 3269
// (ldaps) or 3268 (ldap, with StartTLS as for ldap_urls), plus that DC's own
// dnsHostName. Same TLS and password rules as ldap_urls, so nothing weaker is
// ever used. Each candidate is dialled and bound only when a user was not
// found under base_dn; a one-domain site never gets here on a success. The
// answer is cached (an hour; 5 minutes when nothing was found).
func (l *LDAP) gcDiscover(c conn) []string {
	l.mu.Lock()
	if l.gc != nil && l.now().Before(l.gc.until) {
		u := l.gc.urls
		l.mu.Unlock()
		return u
	}
	l.mu.Unlock()
	st := &gcState{}
	res, err := c.Search(ldap.NewSearchRequest("", ldap.ScopeBaseObject, ldap.NeverDerefAliases, 1, 10, false,
		"(objectClass=*)", []string{"rootDomainNamingContext", "dnsHostName", "isGlobalCatalogReady"}, nil))
	var host string
	isGC := true
	if err == nil && len(res.Entries) == 1 {
		e := res.Entries[0]
		st.root = e.GetAttributeValue("rootDomainNamingContext")
		host = strings.ToLower(e.GetAttributeValue("dnsHostName"))
		isGC = !strings.EqualFold(e.GetAttributeValue("isGlobalCatalogReady"), "FALSE")
	}
	seen := map[string]bool{}
	add := func(h, scheme string) {
		if h == "" {
			return
		}
		port := "3269"
		if scheme == "ldap" {
			port = "3268"
		}
		u := scheme + "://" + net.JoinHostPort(h, port)
		if !seen[u] {
			seen[u] = true
			st.urls = append(st.urls, u)
		}
	}
	scheme := "ldaps"
	for _, u := range l.cfg.LDAPURLs {
		sch, rest, _ := strings.Cut(u, "://")
		h, _, err := net.SplitHostPort(rest)
		if err != nil {
			h = rest
		}
		if sch == "ldap" {
			scheme = "ldap"
		}
		if host != "" && isGC && strings.EqualFold(h, host) {
			add(h, sch) // the DC that answered is a GC: first
		}
	}
	if host != "" && isGC {
		add(host, scheme)
	}
	for _, u := range l.cfg.LDAPURLs {
		sch, rest, _ := strings.Cut(u, "://")
		h, _, err := net.SplitHostPort(rest)
		if err != nil {
			h = rest
		}
		add(h, sch)
	}
	st.until = l.now().Add(gcNotFoundFor)
	l.mu.Lock()
	l.gc = st
	l.mu.Unlock()
	if len(st.urls) > 0 {
		slog.Info("auth: user not under base_dn; trying the Global Catalog found from the domain controller (set api.auth.gc_urls to choose)", "urls", st.urls, "forest", st.root)
	}
	return st.urls
}

// gcWorked marks the discovered Global Catalog as good for an hour (a
// failed one is retried after 5 minutes).
func (l *LDAP) gcWorked() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.gc != nil {
		l.gc.until = l.now().Add(gcFoundFor)
	}
}

// autoGC says whether a sign-in may go to a Global Catalog it found by itself
// (no gc_urls). A group that is not under base_dn: always. An account that is
// not under base_dn: only when it is plainly of another domain (a UPN suffix
// or DOMAIN\ other than api.auth.domain), or base_dn is the domain root (so
// "not under base_dn" can only mean another domain). When base_dn is an OU
// the site may use it to keep accounts out, and that is respected.
func (l *LDAP) autoGC(lg login, err error) bool {
	var t tryGC
	if !errors.As(err, &t) || !t.account {
		return true
	}
	if lg.netbios != "" {
		return true
	}
	if _, suffix, ok := strings.Cut(lg.bind, "@"); ok && !strings.EqualFold(suffix, l.cfg.Domain) {
		return true
	}
	for _, p := range strings.Split(l.cfg.BaseDN, ",") {
		if k, _, _ := strings.Cut(strings.TrimSpace(p), "="); !strings.EqualFold(k, "DC") {
			return false
		}
	}
	return true
}

// definite is an answer about the person or the group (not "the Global
// Catalog could not be reached"): it replaces the DC's own answer.
func definite(err error) bool {
	var ae *AccountError
	return errors.Is(err, ErrNotInGroup) || errors.Is(err, ErrBadCredentials) || errors.Is(err, ErrGroupNotFound) ||
		errors.Is(err, ErrGroupAmbiguous) || errors.Is(err, errAmbiguousAccount) || errors.As(err, &ae)
}

var errAmbiguousAccount = errors.New("auth: that name matches accounts in more than one domain; sign in as name@domain (the UPN)")

// isAccountTry: the DC's answer was "this account is not under base_dn".
func isAccountTry(err error) bool {
	var t tryGC
	return errors.As(err, &t) && t.account
}

// gcFailed forgets the discovered Global Catalog for 5 minutes: it did not answer.
func (l *LDAP) gcFailed() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.gc = &gcState{until: l.now().Add(gcNotFoundFor)}
}
