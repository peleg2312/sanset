package auth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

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

// login parses a typed name. With gc_urls set, DOMAIN\user of a domain other
// than api.auth.domain binds as typed (AD accepts the NetBIOS form of any
// domain of the forest) and finds the account in that domain; without it the
// domain part is dropped as before.
func (l *LDAP) login(in string) (login, bool) {
	lg, ok := parseLogin(in, l.cfg.Domain)
	if !ok || len(l.cfg.GCURLs) == 0 {
		return lg, ok
	}
	u := strings.TrimSpace(in)
	if i := strings.LastIndex(u, `\`); i > 0 && !strings.Contains(u, "@") {
		dom := strings.TrimSpace(u[:i])
		first, _, _ := strings.Cut(l.cfg.Domain, ".")
		if dom != "" && !strings.EqualFold(dom, first) && !strings.EqualFold(dom, l.cfg.Domain) && !strings.ContainsAny(dom, "()*/,=+<>;\"\x00") {
			lg.bind = dom + `\` + strings.TrimSpace(u[i+1:])
			lg.netbios = dom
		}
	}
	return lg, ok
}

// withGC folds the Global Catalog answer into the answer of the domain's DC:
// asked when the account or group is not under base_dn, when the user is
// not in the group there, or when the admin group did not say yes.
func (l *LDAP) withGC(ctx context.Context, lg login, password, username, name string, admin bool, err error) (string, bool, error) {
	need := errors.Is(err, errTryGC) || errors.Is(err, ErrNotInGroup) || (err == nil && !admin && l.cfg.AdminGroup != "")
	if !need {
		return name, admin, err
	}
	n2, a2, err2 := l.gcRoles(ctx, lg, password, username)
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

func (l *LDAP) gcRoles(ctx context.Context, lg login, password, username string) (string, bool, error) {
	c, _, err := l.bindTo(ctx, l.cfg.GCURLs, lg.bind, password, nil)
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
	in, err := l.gcMember(c, l.cfg.Group, sids, acct)
	if err != nil {
		return "", false, err
	}
	if !in {
		return "", false, ErrNotInGroup
	}
	admin := false
	if l.cfg.AdminGroup != "" {
		if a, err := l.gcMember(c, l.cfg.AdminGroup, sids, acct); err != nil {
			slog.Warn("auth: admin group check in the global catalog failed; signing in without settings rights", "err", err)
		} else {
			admin = a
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
			return nil, errors.New("auth: that name matches accounts in more than one domain; sign in as name@domain (the UPN)")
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
