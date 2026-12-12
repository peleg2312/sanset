// Package auth is SANset sign-in: an Active Directory username and password,
// checked by binding to AD as that user, and membership (direct or nested) in
// one AD group set in config. A signed cookie carries the session, so every
// api replica accepts it without shared state.
package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-ldap/ldap/v3"

	"github.com/peleg2312/sanset/internal/config"
)

// Errors a sign-in can end with. The UI shows one message for both, so a
// caller cannot tell a wrong password from a missing group membership.
var (
	ErrBadCredentials = errors.New("wrong username or password")
	ErrNotInGroup     = errors.New("not a member of the allowed group")
)

// AccountError is AD refusing a bind for the account's state, not for a
// wrong password: expired or must-change password, disabled, expired or
// locked account (the "data 532" etc. in AD's answer to a bind). Telling
// "wrong password" here sends people into more tries against a locked
// account; and an expired password was the right one, so it is not a guess.
type AccountError struct {
	Code string // AD's sub-code: 532, 533, 701, 773, 775, 530, 531
	Msg  string // for the person signing in
}

func (e *AccountError) Error() string { return e.Msg }

// adAccountCodes are the bind sub-codes that are not a wrong password.
var adAccountCodes = map[string]string{
	"530": "Active Directory does not allow your account to sign in at this time of day.",
	"531": "Active Directory does not allow your account to sign in from here.",
	"532": "Your Active Directory password has expired. Change it (for example by signing in to Windows), then sign in again.",
	"533": "Your Active Directory account is disabled. Ask the AD team.",
	"701": "Your Active Directory account has expired. Ask the AD team.",
	"773": "Active Directory asks you to change your password first. Change it (for example by signing in to Windows), then sign in again.",
	"775": "Your Active Directory account is locked (too many wrong passwords). Wait for it to unlock or ask the AD team, then sign in again.",
}

// bindRefusal turns AD's invalid-credentials answer into ErrBadCredentials or,
// when AD says why ("..., data 775, v4563"), an *AccountError.
func bindRefusal(err error) error {
	var le *ldap.Error
	if errors.As(err, &le) && le.Err != nil {
		msg := le.Err.Error()
		if i := strings.Index(msg, "data "); i >= 0 {
			code := msg[i+5:]
			if j := strings.IndexAny(code, ", "); j >= 0 {
				code = code[:j]
			}
			if m, ok := adAccountCodes[strings.ToLower(code)]; ok {
				return &AccountError{Code: code, Msg: m}
			}
		}
	}
	return ErrBadCredentials
}

// conn is the part of *ldap.Conn this package uses (a fake in tests).
type conn interface {
	Bind(user, password string) error
	Search(*ldap.SearchRequest) (*ldap.SearchResult, error)
	Close() error
}

// LDAP checks a user against Active Directory.
type LDAP struct {
	cfg  config.Auth
	tls  *tls.Config
	dial func(ctx context.Context, url string) (conn, error)
	now  func() time.Time

	mu   sync.Mutex
	sick map[string]time.Time // DC URL -> until when it is tried last
	gc   *gcState             // Global Catalog found by itself (gc.go)

	learnedNB  string // the domain's short name, read from AD (learnNetBIOS)
	learnTried bool
}

// sickFor is how long a DC that failed is tried after the others.
const sickFor = 5 * time.Minute

// NewLDAP builds the checker; it does not connect yet.
func NewLDAP(cfg config.Auth) (*LDAP, error) {
	tc := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.CAFile != "" {
		pem, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, err
		}
		pool := x509.NewCertPool()
		if !config.AppendCerts(pool, pem) {
			return nil, fmt.Errorf("auth: no certificates in %s (PEM or DER .cer expected)", cfg.CAFile)
		}
		tc.RootCAs = pool
	}
	// No CA file on site: still encrypted, but the DC's certificate is not checked.
	tc.InsecureSkipVerify = cfg.InsecureSkipVerify
	l := &LDAP{cfg: cfg, tls: tc, now: time.Now}
	l.dial = l.dialLDAP
	return l, nil
}

func (l *LDAP) dialLDAP(ctx context.Context, url string) (conn, error) {
	tc := l.tls.Clone()
	if host, _, err := net.SplitHostPort(strings.TrimPrefix(strings.TrimPrefix(url, "ldaps://"), "ldap://")); err == nil {
		tc.ServerName = host
	} else {
		tc.ServerName = strings.TrimPrefix(strings.TrimPrefix(url, "ldaps://"), "ldap://")
	}
	if l.cfg.TLSServerName != "" {
		tc.ServerName = l.cfg.TLSServerName
	}
	if !tc.InsecureSkipVerify {
		// Same chain check as Go's, plus a CN fallback for a certificate with no SAN (cnonly.go).
		tc.InsecureSkipVerify = true
		tc.VerifyConnection = verifyConn(tc.RootCAs, tc.ServerName)
	}
	d := &net.Dialer{Timeout: 5 * time.Second}
	c, err := ldap.DialURL(url, ldap.DialWithDialer(d), ldap.DialWithTLSConfig(tc))
	if err != nil {
		return nil, certHint(err, tc.ServerName)
	}
	c.SetTimeout(10 * time.Second)
	if l.cfg.StartTLS && strings.HasPrefix(url, "ldap://") {
		if err := c.StartTLS(tc); err != nil {
			c.Close()
			return nil, certHint(err, tc.ServerName)
		}
	}
	return c, nil
}

// certHint says plainly what a certificate-name refusal means. Go checks the
// subject alternative names only: a DC certificate with a common name (CN)
// and no SAN is refused. Verification is never turned off for this.
func certHint(err error, name string) error {
	if strings.Contains(err.Error(), "legacy Common Name only") {
		return fmt.Errorf("the domain controller's certificate has no subject alternative name (SAN) and only a common name (CN) that does not match %q. "+
			"Fix: set api.auth.tls_server_name to the CN (the message below names it), or reissue the certificate with a SAN. Certificate checking stays on: %w", name, err)
	}
	var he x509.HostnameError
	if !errors.As(err, &he) && !strings.Contains(err.Error(), "legacy Common Name") && !strings.Contains(err.Error(), "doesn't contain any IP SANs") {
		return err
	}
	return fmt.Errorf("the domain controller's certificate does not match %q: it has no subject alternative name (SAN) for it "+
		"(Go does not accept a certificate that has only a common name). Fix: reissue the DC certificate with a SAN for that name, "+
		"or set api.auth.tls_server_name to a name that is in the certificate's SAN. Certificate checking stays on: %w", name, err)
}

// Username reduces "CORP\user", "user@corp.local" and "user" to "user".
func Username(in string) string {
	u := strings.TrimSpace(in)
	if i := strings.LastIndex(u, `\`); i >= 0 {
		u = u[i+1:]
	}
	if i := strings.Index(u, "@"); i >= 0 {
		u = u[:i]
	}
	return u
}

// login is how a typed name is sent to AD: the bind name and the search
// filter that finds the same account after the bind.
type login struct {
	bind   string // UPN to bind with
	filter string // (sAMAccountName=x) or (userPrincipalName=x@y), escaped
	// sam is set when filter can match two accounts: name@<domain> is the
	// UPN of one account and the implicit UPN of the account whose
	// sAMAccountName is name. AD binds the UPN match first, so the groups
	// must be read from the account that was bound (see account).
	sam string
	// netbios is the DOMAIN of a typed DOMAIN\user of another domain
	// (only with api.auth.gc_urls; see gc.go).
	netbios string
}

// parseLogin accepts "user", "DOMAIN\user" and "user@upn.suffix". A UPN is
// kept as typed (its suffix may differ from api.auth.domain) and the account
// is found by userPrincipalName; the others by sAMAccountName.
func parseLogin(in, domain string) (login, bool) {
	u := strings.TrimSpace(in)
	if i := strings.LastIndex(u, `\`); i >= 0 {
		u = u[i+1:]
	}
	// AD allows a space inside a sAMAccountName ("j doe"); the ends are trimmed.
	if u == "" || strings.ContainsAny(u, "()*\\/,=+<>;\"\x00") {
		return login{}, false
	}
	if name, suffix, ok := strings.Cut(u, "@"); ok {
		if name == "" || suffix == "" || strings.Contains(suffix, "@") {
			return login{}, false
		}
		if strings.EqualFold(suffix, domain) {
			// name@<domain> is also AD's implicit UPN of sAMAccountName
			// "name", which binds even when the account's userPrincipalName
			// has another suffix (corp.com) or is empty: find it either way.
			return login{bind: u, filter: "(|(userPrincipalName=" + ldap.EscapeFilter(u) + ")(sAMAccountName=" + ldap.EscapeFilter(name) + "))", sam: name}, true
		}
		return login{bind: u, filter: "(userPrincipalName=" + ldap.EscapeFilter(u) + ")"}, true
	}
	return login{bind: u + "@" + domain, filter: "(sAMAccountName=" + ldap.EscapeFilter(u) + ")"}, true
}

// Sendable reports whether a sign-in would be sent to AD at all: a username
// SANset can parse and a password that is not empty. Anything else is refused
// before any bind, so it is not a guess and does not count towards lockout.
func Sendable(username, password string) bool {
	_, ok := parseLogin(username, "x")
	return ok && password != ""
}

// nestedMember is AD's LDAP_MATCHING_RULE_IN_CHAIN: membership through nested groups.
const nestedMember = "1.2.840.113556.1.4.1941"

// Check binds as the user and confirms group membership. It returns the
// user's display name.
func (l *LDAP) Check(ctx context.Context, username, password string) (string, error) {
	name, _, err := l.CheckRoles(ctx, username, password)
	return name, err
}

// tryNext reports whether a bind error means "this DC did not take the
// bind" (busy, unavailable), so the next DC is tried. A DC that answers
// busy or unavailable checked no password.
func tryNext(err error) bool {
	return ldap.IsErrorAnyOf(err, ldap.LDAPResultBusy, ldap.LDAPResultUnavailable)
}

// order is the DCs to try: the healthy ones in config order, then the ones
// that failed in the last sickFor.
func (l *LDAP) order() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	var ok, bad []string
	for _, u := range l.cfg.LDAPURLs {
		if until, s := l.sick[u]; s && now.Before(until) {
			bad = append(bad, u)
		} else {
			delete(l.sick, u)
			ok = append(ok, u)
		}
	}
	return append(ok, bad...)
}

func (l *LDAP) markSick(u string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sick == nil {
		l.sick = map[string]time.Time{}
	}
	l.sick[u] = l.now().Add(sickFor)
}

// bind dials the domain controllers in order and binds on the first that
// answers. A wrong password ends it at once (the next DC would say the same).
//
// A DC that cannot be dialled (down, refused, TLS handshake) saw no password,
// so the next is tried. A bind that was sent but got no answer (timeout,
// connection dropped) may have reached AD: trying it on the next DC could
// count one wrong password twice towards the site's lockout of 5, so the
// sign-in ends there ("try again") and that DC is tried last for 5 minutes.
func (l *LDAP) bind(ctx context.Context, user, password string, skip map[string]bool) (conn, string, error) {
	return l.bindTo(ctx, l.order(), user, password, skip)
}

func (l *LDAP) bindTo(ctx context.Context, urls []string, user, password string, skip map[string]bool) (conn, string, error) {
	var last error
	for _, u := range urls {
		if skip[u] {
			continue
		}
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		c, err := l.dial(ctx, u)
		if err != nil {
			slog.Warn("auth: domain controller unreachable", "url", u, "err", err)
			l.markSick(u)
			last = err
			continue
		}
		err = c.Bind(user, password)
		if err == nil {
			return c, u, nil
		}
		c.Close()
		// 34 (invalid DN syntax): AD answers it for a bind name it cannot
		// read at all (a guess from field reports: no account can have that
		// name). It is the person's typo, not "AD is down".
		if ldap.IsErrorAnyOf(err, ldap.LDAPResultInvalidCredentials, ldap.LDAPResultInvalidDNSyntax) {
			return nil, "", bindRefusal(err)
		}
		if !tryNext(err) {
			var ne net.Error
			if errors.As(err, &ne) || ldap.IsErrorWithCode(err, ldap.ErrorNetwork) || ldap.IsErrorWithCode(err, ldap.LDAPResultTimeLimitExceeded) {
				l.markSick(u)
				slog.Warn("auth: domain controller did not answer the bind; not retried on another DC so a wrong password is not counted twice", "url", u, "err", err)
				return nil, "", fmt.Errorf("auth: %s did not answer the sign-in in time; try again (the next try starts at another DC): %w", u, err)
			}
			return nil, "", fmt.Errorf("auth: bind: %w", err)
		}
		slog.Warn("auth: domain controller did not take the bind; trying the next", "url", u, "err", err)
		l.markSick(u)
		last = err
	}
	return nil, "", fmt.Errorf("auth: no domain controller reachable: %w", last)
}

// CheckRoles is Check that also reports membership of api.auth.admin_group
// (who may change settings in the UI).
func (l *LDAP) CheckRoles(ctx context.Context, username, password string) (string, bool, error) {
	lg, ok := l.login(username)
	// An empty password is an "unauthenticated bind", which AD accepts for any name.
	if !ok || password == "" {
		return "", false, ErrBadCredentials
	}
	// The password was accepted by a DC; if that DC then hangs or drops on
	// the group searches, it is marked sick and the next DC is asked. A second
	// bind with the right password adds nothing to AD's bad-password count.
	skip := map[string]bool{}
	for {
		c, u, err := l.bind(ctx, lg.bind, password, skip)
		if err != nil {
			return "", false, err
		}
		name, admin, err := l.roles(c, lg, username)
		if err == nil {
			l.learnNetBIOS(c)
		}
		gcURLs := l.cfg.GCURLs
		orig := err
		if len(gcURLs) == 0 && errors.Is(err, errTryGC) {
			if l.autoGC(lg, err) {
				gcURLs = l.gcDiscover(c) // rootDSE on the bound connection
			}
			if len(gcURLs) == 0 {
				err = withoutGC(err)
			}
		}
		c.Close()
		if len(gcURLs) > 0 {
			name, admin, err = l.withGC(ctx, gcURLs, lg, password, username, name, admin, err)
			if err == nil && len(l.cfg.GCURLs) == 0 {
				l.gcWorked()
			}
			if len(l.cfg.GCURLs) == 0 && err != nil && (!definite(err) || errors.Is(err, ErrNotInGroup) && !isAccountTry(orig)) {
				l.gcFailed()
				err = withoutGC(orig) // no Global Catalog answered: the DC's own answer stands
			}
		}
		if err != nil && transient(err) && len(skip)+1 < len(l.cfg.LDAPURLs) {
			slog.Warn("auth: domain controller took the bind but did not answer the searches; trying the next", "url", u, "err", err)
			l.markSick(u)
			skip[u] = true
			continue
		}
		return name, admin, err
	}
}

// transient reports whether err is the DC (or the network to it) failing,
// not an answer about the account or the group.
func transient(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) || ldap.IsErrorAnyOf(err, ldap.ErrorNetwork, ldap.LDAPResultTimeLimitExceeded, ldap.LDAPResultBusy, ldap.LDAPResultUnavailable)
}

// roles reads the group answers on a bound connection. A member of any one
// of the allowed groups (api.auth group and groups) may sign in.
func (l *LDAP) roles(c conn, lg login, username string) (string, bool, error) {
	e, err := l.memberOfAny(c, lg, l.cfg.AllowedGroups())
	if err != nil {
		return "", false, err
	}
	admin := false
	for _, g := range l.cfg.AdminGroupList() {
		if adm, err := l.groupDN(c, g); err != nil {
			slog.Warn("auth: admin group lookup failed; signing in without its settings rights", "group", g, "err", err)
		} else if ae, err := l.member(c, lg, adm); err != nil {
			slog.Warn("auth: admin group membership search failed; signing in without its settings rights", "group", g, "err", err)
		} else if ae != nil {
			admin = true
			break
		}
	}
	if n := e.GetAttributeValue("displayName"); n != "" {
		return n, admin, nil
	}
	if n := e.GetAttributeValue("sAMAccountName"); n != "" {
		return n, admin, nil
	}
	return Username(username), admin, nil
}

// memberOfAny returns the account entry when it is in one of groups. The
// first group that says yes wins. When none does, the answer is the most
// telling one: the account is not under base_dn (ask the Global Catalog), a
// DC failure (try the next DC), "not in the group" when at least one group
// was found (a missing or ambiguous other group is only logged, and a group
// not under base_dn still sends the sign-in to the Global Catalog), else
// the group lookup error.
func (l *LDAP) memberOfAny(c conn, lg login, groups []string) (*ldap.Entry, error) {
	var notFound, cfgErr, other error
	checked := false
	for _, g := range groups {
		dn, err := l.groupDN(c, g)
		if errors.Is(err, ErrGroupNotFound) {
			if notFound == nil {
				notFound = err
			}
			continue
		}
		if errors.Is(err, ErrGroupAmbiguous) {
			if cfgErr == nil {
				cfgErr = err
			}
			continue
		}
		if err != nil {
			if other == nil {
				other = err
			}
			continue
		}
		e, err := l.member(c, lg, dn)
		if errors.Is(err, errNoAccount) {
			return nil, tryGC{orig: ErrNotInGroup, account: true}
		}
		if err != nil {
			if other == nil {
				other = err
			}
			continue
		}
		if e != nil {
			return e, nil
		}
		checked = true
	}
	if other != nil {
		return nil, other
	}
	if checked {
		if notFound != nil || cfgErr != nil {
			slog.Warn("auth: an allowed group was not found or is ambiguous; set its full DN", "not_found", notFound, "ambiguous", cfgErr)
		}
		if notFound != nil {
			return nil, tryGC{orig: ErrNotInGroup} // that group may be in another domain
		}
		return nil, ErrNotInGroup
	}
	if notFound != nil && cfgErr == nil {
		return nil, tryGC{orig: notFound} // the group may be in another domain
	}
	if cfgErr != nil {
		return nil, cfgErr
	}
	return nil, ErrNotInGroup
}

// member finds the signed-in account when it is in the group: directly or
// through nested groups (memberOf in chain), or because the group is its
// primary group. AD lists the primary group (Domain Users for nearly every
// account) in primaryGroupID only, never in memberOf, so the chain search
// alone says "not a member" of Domain Users. nil: not a member.
func (l *LDAP) member(c conn, lg login, group string) (*ldap.Entry, error) {
	if lg.sam != "" {
		return l.memberOfBound(c, lg, group)
	}
	res, err := c.Search(ldap.NewSearchRequest(l.cfg.BaseDN, ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, 2, 10, false,
		fmt.Sprintf("(&(objectClass=user)%s(memberOf:%s:=%s))", lg.filter, nestedMember, ldap.EscapeFilter(group)),
		[]string{"displayName", "sAMAccountName"}, nil))
	if ldap.IsErrorWithCode(err, ldap.LDAPResultSizeLimitExceeded) {
		// 3 or more accounts share this name (duplicate UPNs): ambiguous,
		// refused like 2 matches below, not reported as a directory error.
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("auth: membership search: %w", err)
	}
	if len(res.Entries) == 1 {
		return res.Entries[0], nil
	}
	if len(res.Entries) > 1 {
		return nil, nil
	}
	// Not through memberOf: is the group the account's primary group? Only
	// asked of non-members, one more search each.
	ur, err := c.Search(ldap.NewSearchRequest(l.cfg.BaseDN, ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, 2, 10, false,
		fmt.Sprintf("(&(objectClass=user)%s)", lg.filter), []string{"displayName", "sAMAccountName", "primaryGroupID"}, nil))
	if err == nil && len(ur.Entries) == 0 {
		return nil, errNoAccount // not under base_dn: another domain?
	}
	if err != nil || len(ur.Entries) != 1 {
		return nil, nil // the memberOf answer stands; this check is only extra
	}
	return l.primaryMember(c, ur.Entries[0], group), nil
}

// account finds the entry of the account the bind name reached. AD tries the
// bind name as a userPrincipalName first, then as sAMAccountName@domain; when
// one account's sAMAccountName is another's UPN prefix both match lg.filter,
// and taking "the one in the group" would sign the first person in with the
// second person's groups. nil: no such account.
func (l *LDAP) account(c conn, lg login) (*ldap.Entry, error) {
	res, err := c.Search(ldap.NewSearchRequest(l.cfg.BaseDN, ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, 5, 10, false,
		fmt.Sprintf("(&(objectClass=user)%s)", lg.filter), []string{"displayName", "sAMAccountName", "userPrincipalName", "primaryGroupID"}, nil))
	if err != nil {
		return nil, fmt.Errorf("auth: account search: %w", err)
	}
	for _, e := range res.Entries {
		if strings.EqualFold(e.GetAttributeValue("userPrincipalName"), lg.bind) {
			return e, nil
		}
	}
	for _, e := range res.Entries {
		if strings.EqualFold(e.GetAttributeValue("sAMAccountName"), lg.sam) {
			return e, nil
		}
	}
	return nil, nil
}

// memberOfBound is member for a login that can match two accounts: the bound
// account is found first, then only that entry is tested for the group.
func (l *LDAP) memberOfBound(c conn, lg login, group string) (*ldap.Entry, error) {
	acct, err := l.account(c, lg)
	if err == nil && acct == nil {
		return nil, errNoAccount
	}
	if err != nil {
		return nil, err
	}
	res, err := c.Search(ldap.NewSearchRequest(acct.DN, ldap.ScopeBaseObject, ldap.NeverDerefAliases, 1, 10, false,
		fmt.Sprintf("(&(objectClass=user)(memberOf:%s:=%s))", nestedMember, ldap.EscapeFilter(group)),
		[]string{"displayName", "sAMAccountName"}, nil))
	if err != nil {
		return nil, fmt.Errorf("auth: membership search: %w", err)
	}
	if len(res.Entries) == 1 {
		return acct, nil
	}
	return l.primaryMember(c, acct, group), nil
}

// primaryMember returns e when group is its primary group (primaryGroupID is
// the group's RID), else nil. Failures answer nil: the memberOf answer stands.
func (l *LDAP) primaryMember(c conn, e *ldap.Entry, group string) *ldap.Entry {
	pg := e.GetAttributeValue("primaryGroupID")
	if pg == "" {
		return nil
	}
	gr, err := c.Search(ldap.NewSearchRequest(group, ldap.ScopeBaseObject, ldap.NeverDerefAliases, 1, 10, false,
		"(objectClass=group)", []string{"objectSid"}, nil))
	if err != nil || len(gr.Entries) != 1 {
		return nil
	}
	if rid, ok := sidRID(gr.Entries[0].GetRawAttributeValue("objectSid")); ok && strconv.FormatUint(uint64(rid), 10) == pg {
		return e
	}
	return nil
}

// sidRID is the last sub-authority (the relative id) of a binary SID.
func sidRID(b []byte) (uint32, bool) {
	if len(b) < 12 || b[0] != 1 || int(b[1])*4+8 != len(b) || b[1] == 0 {
		return 0, false
	}
	return binary.LittleEndian.Uint32(b[len(b)-4:]), true
}

// Group lookup errors: the configured group name is a config problem, not
// the user's, and the UI says so.
var (
	ErrGroupNotFound  = errors.New("auth: the group in api.auth matches no AD group")
	ErrGroupAmbiguous = errors.New("auth: the group in api.auth matches more than one AD group")
)

// groupDN takes the configured group as a DN, or looks a name up.
func (l *LDAP) groupDN(c conn, g string) (string, error) {
	g = strings.TrimSpace(g)
	if strings.Contains(g, "=") {
		return g, nil
	}
	// "CORP\SANset Users" is how Windows shows a group: the name is after the backslash.
	if i := strings.LastIndex(g, `\`); i >= 0 {
		g = strings.TrimSpace(g[i+1:])
	}
	f := ldap.EscapeFilter(g)
	res, err := c.Search(ldap.NewSearchRequest(l.cfg.BaseDN, ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, 2, 10, false,
		fmt.Sprintf("(&(objectClass=group)(|(cn=%s)(sAMAccountName=%s)))", f, f), []string{"dn"}, nil))
	if ldap.IsErrorWithCode(err, ldap.LDAPResultSizeLimitExceeded) {
		// More than the 2 asked for: the name is ambiguous, not AD down.
		return "", fmt.Errorf("%w: %q under %s; set it to its full DN", ErrGroupAmbiguous, g, l.cfg.BaseDN)
	}
	if err != nil {
		return "", fmt.Errorf("auth: group search: %w", err)
	}
	switch len(res.Entries) {
	case 1:
		return res.Entries[0].DN, nil
	case 0:
		return "", fmt.Errorf("%w: %q under %s; check the name or set its full DN", ErrGroupNotFound, g, l.cfg.BaseDN)
	default:
		return "", fmt.Errorf("%w: %q under %s; set it to its full DN", ErrGroupAmbiguous, g, l.cfg.BaseDN)
	}
}

// Checker is what the HTTP layer needs (LDAP, or a stub in tests).
type Checker interface {
	Check(ctx context.Context, username, password string) (string, error)
}

// RoleChecker is a Checker that also tells whether the user is an admin.
type RoleChecker interface {
	CheckRoles(ctx context.Context, username, password string) (name string, admin bool, err error)
}

// CookieName is the session cookie.
const CookieName = "sanset_session"

// Session is what the cookie carries.
type Session struct {
	User    string `json:"u"`
	Name    string `json:"n"`
	Expires int64  `json:"e"`
	Admin   bool   `json:"a,omitempty"` // admin at sign-in; lasts the session (see Handler.Session)
	ID      string `json:"i,omitempty"` // random; sign-out revokes it on every replica
	Issued  int64  `json:"t,omitempty"` // unix milliseconds

	// AdminEnded: Admin was set at sign-in but no longer counts (AdminFor
	// passed, or the sign-out list cannot be read). Not in the cookie.
	AdminEnded string `json:"-"`
}

// Sessions signs and checks session cookies. The key file is read again
// when it changes (a mounted Secret updates in place), at most every
// keyCheck, so a rotated key takes effect without a restart. Sessions
// signed with the old key end then.
type Sessions struct {
	file string
	ttl  time.Duration
	now  func() time.Time

	mu      sync.Mutex
	key     []byte
	prev    []byte    // the key before the last rotation, while the overlap lasts
	rotated time.Time // when this pod saw the rotation
	mod     time.Time // key file modification time when read
	checked time.Time
}

const keyCheck = 30 * time.Second

func readKey(keyFile string) ([]byte, time.Time, error) {
	st, err := os.Stat(keyFile)
	if err != nil {
		return nil, time.Time{}, err
	}
	b, err := os.ReadFile(keyFile)
	if err != nil {
		return nil, time.Time{}, err
	}
	key := []byte(strings.TrimSpace(string(b)))
	if len(key) < 32 {
		return nil, time.Time{}, fmt.Errorf("auth: %s holds %d bytes; use at least 32 random bytes", keyFile, len(key))
	}
	return key, st.ModTime(), nil
}

// NewSessions reads the shared signing key.
func NewSessions(keyFile string, ttl time.Duration) (*Sessions, error) {
	key, mod, err := readKey(keyFile)
	if err != nil {
		return nil, err
	}
	return &Sessions{file: keyFile, key: key, mod: mod, ttl: ttl, now: time.Now, checked: time.Now()}, nil
}

// Key rotation: a mounted Secret reaches the api pods up to ~90 s apart. For
// keyGrace after a pod sees a new key it still SIGNS with the old one (a pod
// that has not seen the new key yet can then verify the cookie) and it keeps
// the old key for verifying until 2*keyGrace (cookies issued before the
// change stay valid across the overlap). A cookie that fails every key makes
// the pod look at the file again at once (at most once a second), so a pod
// that is behind catches up on the first bounce instead of in 30 s.
const (
	keyGrace    = 3 * time.Minute
	keyForceMin = time.Second
)

// reload re-reads the key file when its modification time changed (s.mu held).
func (s *Sessions) reload() {
	if st, err := os.Stat(s.file); err != nil || st.ModTime().Equal(s.mod) {
		return
	}
	key, mod, err := readKey(s.file)
	if err != nil {
		slog.Warn("auth: session key file changed but cannot be used; keeping the old key", "err", err)
		return
	}
	if !hmac.Equal(key, s.key) {
		slog.Info("auth: session key changed; earlier sessions end after the overlap", "overlap", 2*keyGrace)
		s.prev, s.rotated = s.key, s.now()
	}
	s.key, s.mod = key, mod
}

// keys returns the key to sign with and the keys that verify. force: look at
// the file now (rate-limited) instead of at the next keyCheck.
func (s *Sessions) keys(force bool) (sign []byte, verify [][]byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if s.file != "" {
		wait := keyCheck
		if force {
			wait = keyForceMin
		}
		if now.Sub(s.checked) >= wait {
			s.checked = now
			s.reload()
		}
	}
	sign, verify = s.key, [][]byte{s.key}
	if s.prev != nil {
		age := s.now().Sub(s.rotated)
		if age < 2*keyGrace {
			verify = append(verify, s.prev)
		} else {
			s.prev = nil
		}
		if age < keyGrace && s.prev != nil {
			sign = s.prev
		}
	}
	return sign, verify
}

func mac(key, b []byte) string {
	m := hmac.New(sha256.New, key)
	m.Write(b)
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func (s *Sessions) sign(b []byte) string {
	k, _ := s.keys(false)
	return mac(k, b)
}

// valid reports whether sig is b's signature under any key still accepted.
func (s *Sessions) valid(b []byte, sig string) bool {
	for _, force := range []bool{false, true} {
		_, vk := s.keys(force)
		for _, k := range vk {
			if hmac.Equal([]byte(sig), []byte(mac(k, b))) {
				return true
			}
		}
	}
	return false
}

// Issue returns a cookie value for user.
func (s *Sessions) Issue(user, name string) (string, time.Time) {
	return s.IssueRole(user, name, false)
}

// IssueRole is Issue for a user who may be an admin.
func (s *Sessions) IssueRole(user, name string, admin bool) (string, time.Time) {
	now := s.now()
	exp := now.Add(s.ttl)
	b, _ := json.Marshal(Session{User: user, Name: name, Expires: exp.Unix(), Admin: admin, ID: NewSessionID(), Issued: now.UnixMilli()})
	return base64.RawURLEncoding.EncodeToString(b) + "." + s.sign(b), exp
}

// Parse checks a cookie value.
func (s *Sessions) Parse(v string) (*Session, bool) {
	body, sig, ok := strings.Cut(v, ".")
	if !ok {
		return nil, false
	}
	b, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil || !s.valid(b, sig) {
		return nil, false
	}
	var ss Session
	if json.Unmarshal(b, &ss) != nil || s.now().Unix() >= ss.Expires {
		return nil, false
	}
	return &ss, true
}

// Handler serves /api/login, /api/logout and /api/me, and guards the rest of /api/.
//
// Set Check and Sessions before serving, or call Configure at any time (the
// Settings screen turns sign-in on or changes it without a restart). With
// neither set, sign-in is off and Guard lets everything through.
type Handler struct {
	Check    Checker
	Sessions *Sessions
	// Lockout per api replica over 30 minutes; 0 = 1 per username, 20 per
	// client address. Configure sets them from api.auth.
	MaxFailures      int
	MaxFailuresPerIP int
	// AllowInsecureLogin takes passwords over plain HTTP (lab only).
	AllowInsecureLogin bool
	// TrustedProxies: peers whose X-Forwarded-For is believed (Configure sets
	// them from api.auth.trusted_proxies). Empty: the header is ignored.
	TrustedProxies []netip.Prefix
	// Revoked is the sign-out list (revoke.go). Nil: one is made on first
	// use, local to this replica. Set it before serving.
	Revoked *Revocations

	cmu       sync.RWMutex // guards the fields above after Configure
	mu        sync.Mutex
	failures  map[string][]time.Time          // "u:<user>", last 30 minutes
	ipUsers   map[string]map[string]time.Time // client address -> usernames that failed from it -> last failure
	proxyHint sync.Once
}

// Configure applies api.auth while running: on, changed or off. Sessions stay
// valid while the session key file holds the same key. On an error the
// running sign-in stays.
func (h *Handler) Configure(a config.Auth) error {
	var chk Checker
	var sess *Sessions
	if a.Enabled() {
		l, err := NewLDAP(a)
		if err != nil {
			return err
		}
		if sess, err = NewSessions(a.SessionKeyFile, a.SessionTTL.Duration); err != nil {
			return err
		}
		chk = l
	}
	var proxies []netip.Prefix
	for _, p := range a.TrustedProxies {
		pf, err := config.ParseProxy(p)
		if err != nil {
			return fmt.Errorf("auth: trusted_proxies %q: %w", p, err)
		}
		proxies = append(proxies, pf)
	}
	h.cmu.Lock()
	h.TrustedProxies = proxies
	h.Check, h.Sessions = chk, sess
	h.MaxFailures, h.MaxFailuresPerIP, h.AllowInsecureLogin = a.MaxFailures, a.MaxFailuresPerIP, a.AllowInsecureLogin
	h.cmu.Unlock()
	return nil
}

func (h *Handler) state() (Checker, *Sessions) {
	h.cmu.RLock()
	defer h.cmu.RUnlock()
	if h.Check == nil || h.Sessions == nil {
		return nil, nil
	}
	return h.Check, h.Sessions
}

// On reports whether sign-in is on.
func (h *Handler) On() bool {
	_, s := h.state()
	return s != nil
}

const (
	defaultMaxFailures      = 1 // per replica: 3 replicas stay under the site's AD lockout of 5
	defaultMaxFailuresPerIP = 20
	failureWindow           = 30 * time.Minute
)

func (h *Handler) limits() (user, ip int, insecure bool) {
	h.cmu.RLock()
	defer h.cmu.RUnlock()
	user, ip = h.MaxFailures, h.MaxFailuresPerIP
	if user <= 0 {
		user = defaultMaxFailures
	}
	if ip <= 0 {
		ip = defaultMaxFailuresPerIP
	}
	return user, ip, h.AllowInsecureLogin
}

// recent returns key's failures inside the window (h.mu held).
func (h *Handler) recent(key string, now time.Time) []time.Time {
	var keep []time.Time
	for _, t := range h.failures[key] {
		if now.Sub(t) < failureWindow {
			keep = append(keep, t)
		}
	}
	if len(keep) == 0 {
		delete(h.failures, key)
	} else {
		h.failures[key] = keep
	}
	return keep
}

// Attempt is attempt for other places that send a password to AD (the
// Settings screen's test sign-in), so they share this replica's per-user and
// per-address count with sign-in itself.
func (h *Handler) Attempt(username, ip string) (ok bool, undo func()) {
	return h.attempt(LockKey(username), ip)
}

// LockKey is the name failures are counted under: "CORP\JDoe",
// "jdoe@corp.local" and "jdoe" are the same account.
func LockKey(username string) string { return strings.ToLower(Username(username)) }

// ClientIP is the address the request came from (see clientIP); with
// trusted_proxies set, the client the proxy says it forwarded for.
//
// X-Forwarded-For is read only when the TCP peer is a trusted proxy, and then
// from the right: the first address (walking right to left) that is not itself
// a trusted proxy. Everything left of that is whatever the client wrote, so a
// client cannot pick its own address, nor use a fresh one per attempt to
// dodge the limit. A trusted proxy that sent no usable header gives "": the
// per-address count is skipped for it (every client would share one key and
// 20 wrong passwords from anybody would lock the whole site out); the
// per-username limit still applies.
func (h *Handler) ClientIP(r *http.Request) string {
	peer := clientIP(r)
	h.cmu.RLock()
	trusted := h.TrustedProxies
	h.cmu.RUnlock()
	isProxy := func(a netip.Addr) bool {
		for _, p := range trusted {
			if p.Contains(a.Unmap()) {
				return true
			}
		}
		return false
	}
	pa, err := netip.ParseAddr(peer)
	if err != nil || !isProxy(pa) {
		// A private peer that forwards for somebody is most likely an ingress
		// that is not in trusted_proxies. It is NOT trusted on its own (any
		// host of the LAN can write the header); the per-address limit counts
		// distinct usernames, so it cannot lock everyone out. Say what to set.
		if err == nil && len(trusted) == 0 && r.Header.Get("X-Forwarded-For") != "" && (pa.IsPrivate() || pa.IsLoopback()) {
			h.proxyHint.Do(func() {
				slog.Info("auth: requests arrive through a proxy at a private address; set api.auth.trusted_proxies to it so the per-address sign-in limit sees the real client", "proxy", peer)
			})
		}
		return peer
	}
	xs := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(xs) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(strings.TrimSpace(xs[i]))
		if err != nil {
			return "" // garbage from the proxy side: do not guess
		}
		if !isProxy(a) {
			return a.Unmap().String()
		}
	}
	return ""
}

// ClientIP is the TCP peer address, for callers with no Handler.
func ClientIP(r *http.Request) string { return clientIP(r) }

// attempt counts a sign-in as failed before AD is asked, so parallel
// attempts cannot pass the limit. It reports false (nothing counted) when the
// username or client address is already locked. Call undo when the attempt
// turns out not to be a wrong password.
func (h *Handler) attempt(user, ip string) (ok bool, undo func()) {
	maxU, maxIP, _ := h.limits()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.failures == nil {
		h.failures = map[string][]time.Time{}
	}
	if h.ipUsers == nil {
		h.ipUsers = map[string]map[string]time.Time{}
	}
	now := time.Now()
	ku := "u:" + user
	byIP := ip != "" // "": a trusted proxy gave no client address; only the username counts
	// The address limit counts DISTINCT usernames that failed from it, not
	// failures: one person mistyping many times is the per-username limit's
	// business, and behind an ingress that is not in trusted_proxies every
	// request has the same address, where 20 repeated failures of a few people
	// must not lock out everybody. Many different names from one address is
	// a spray. A name that is already counted for the address can try again
	// (its own limit applies); a new name is refused once the set is full.
	var prev time.Time
	var had bool
	if byIP {
		users := h.ipUsersRecent(ip, now)
		prev, had = users[user]
		if _, known := users[user]; !known && len(users) >= maxIP {
			return false, func() {}
		}
	}
	if len(h.recent(ku, now)) >= maxU {
		return false, func() {}
	}
	h.failures[ku] = append(h.failures[ku], now)
	if byIP {
		if h.ipUsers[ip] == nil {
			h.ipUsers[ip] = map[string]time.Time{}
		}
		h.ipUsers[ip][user] = now
	}
	return true, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		ts := h.failures[ku]
		for i := len(ts) - 1; i >= 0; i-- {
			if ts[i].Equal(now) {
				h.failures[ku] = append(ts[:i:i], ts[i+1:]...)
				break
			}
		}
		if len(h.failures[ku]) == 0 {
			delete(h.failures, ku)
		}
		if byIP && h.ipUsers[ip] != nil {
			if had {
				h.ipUsers[ip][user] = prev
			} else {
				delete(h.ipUsers[ip], user)
			}
			if len(h.ipUsers[ip]) == 0 {
				delete(h.ipUsers, ip)
			}
		}
	}
}

// ipUsersRecent is the usernames that failed from ip inside the window (h.mu held).
func (h *Handler) ipUsersRecent(ip string, now time.Time) map[string]time.Time {
	m := h.ipUsers[ip]
	for u, t := range m {
		if now.Sub(t) >= failureWindow {
			delete(m, u)
		}
	}
	if len(m) == 0 {
		delete(h.ipUsers, ip)
		return nil
	}
	return m
}

// clientIP is the address the request came from (the pod sees the node or
// load balancer address when traffic is NATed; docs/signin.md).
func clientIP(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func secure(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// Login takes {"username","password"} as JSON.
func (h *Handler) Login(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "send JSON"})
		return
	}
	chk, sessions := h.state()
	if sessions == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "sign-in is off"})
		return
	}
	if _, _, insecure := h.limits(); !secure(r) && !insecure {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Sign-in needs HTTPS. Open SANset with https://, or set api.tls (docs/signin.md)."})
		return
	}
	var in struct{ Username, Password string }
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	user := LockKey(in.Username)
	if !Sendable(in.Username, in.Password) {
		// Nothing goes to AD, so it is not counted (a typo cannot lock anyone out).
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Type your username and password."})
		return
	}
	tries := readTries(r)
	if tries.count(user, time.Now()) >= BrowserMaxFailures {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": tooMany})
		return
	}
	ok, undo := h.attempt(user, h.ClientIP(r))
	if !ok {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": tooMany})
		return
	}
	var name string
	var admin bool
	var err error
	var acct *AccountError
	if rc, ok := chk.(RoleChecker); ok {
		name, admin, err = rc.CheckRoles(r.Context(), in.Username, in.Password)
	} else {
		name, err = chk.Check(r.Context(), in.Username, in.Password)
	}
	switch {
	case errors.Is(err, ErrBadCredentials):
		// The attempt stays counted, here and in the browser (all pods).
		slog.Info("sign-in refused", "user", user, "reason", err.Error())
		tries.add(user, time.Now())
		tries.set(w, r)
		time.Sleep(time.Second)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Wrong username or password, or you are not in the SANset group."})
		return
	case errors.As(err, &acct):
		// AD refused for the account's state (locked, expired password...),
		// not a wrong password: say so, and do not count it.
		undo()
		slog.Info("sign-in refused", "user", user, "reason", "account state", "ad_code", acct.Code)
		time.Sleep(time.Second)
		writeJSON(w, http.StatusForbidden, map[string]string{"error": err.Error()})
		return
	case errors.Is(err, ErrNotInGroup):
		// The password was right: not a guess, so it does not count.
		undo()
		slog.Info("sign-in refused", "user", user, "reason", err.Error())
		time.Sleep(time.Second)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Wrong username or password, or you are not in the SANset group."})
		return
	case errors.Is(err, ErrGroupNotFound), errors.Is(err, ErrGroupAmbiguous):
		undo()
		slog.Error("sign-in failed: api.auth group", "user", user, "err", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "The SANset group in api.auth matches no AD group, or more than one. Set it to the group's full DN."})
		return
	case err != nil:
		undo()
		slog.Error("sign-in failed", "user", user, "err", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Cannot reach Active Directory. Try again, or check api.auth in the config."})
		return
	}
	undo()
	if tries.forget(user) {
		tries.set(w, r)
	}
	slog.Info("signed in", "user", user, "admin", admin)
	v, exp := sessions.IssueRole(user, name, admin)
	http.SetCookie(w, &http.Cookie{Name: CookieName, Value: v, Path: "/", Expires: exp, HttpOnly: true, Secure: secure(r), SameSite: http.SameSiteStrictMode})
	writeJSON(w, http.StatusOK, map[string]string{"user": user, "name": name})
}

const tooMany = "Too many wrong passwords. Try again in 30 minutes, so Active Directory does not lock your account."

// BrowserMaxFailures is how many wrong passwords one browser may send for a
// username in 30 minutes, whichever api pod answers. The per-pod count is
// lost when a pod restarts (a rolling upgrade starts 3 fresh ones); this
// count travels with the browser, so a person retrying through an upgrade
// stays below the site's AD lockout of 5.
const BrowserMaxFailures = 3

// triesCookie holds the browser's recent wrong passwords per username. It is
// not signed: it can only refuse its own browser, never let one through.
const triesCookie = "sanset_tries"

type tries map[string][]int64 // username -> unix seconds

func readTries(r *http.Request) tries {
	t := tries{}
	if c, err := r.Cookie(triesCookie); err == nil {
		if b, err := base64.RawURLEncoding.DecodeString(c.Value); err == nil {
			json.Unmarshal(b, &t)
		}
	}
	return t
}

func (t tries) count(user string, now time.Time) int {
	n := 0
	for _, at := range t[user] {
		if now.Sub(time.Unix(at, 0)) < failureWindow {
			n++
		}
	}
	return n
}

func (t tries) add(user string, now time.Time) {
	for u, ts := range t { // drop old entries so the cookie stays small
		keep := ts[:0]
		for _, at := range ts {
			if now.Sub(time.Unix(at, 0)) < failureWindow {
				keep = append(keep, at)
			}
		}
		if len(keep) == 0 {
			delete(t, u)
		} else {
			t[u] = keep
		}
	}
	if len(t) >= 8 && t[user] == nil {
		return // a shared browser: the per-pod count still applies
	}
	t[user] = append(t[user], now.Unix())
}

func (t tries) forget(user string) bool {
	if _, ok := t[user]; !ok {
		return false
	}
	delete(t, user)
	return true
}

func (t tries) set(w http.ResponseWriter, r *http.Request) {
	c := &http.Cookie{Name: triesCookie, Path: "/api/login", HttpOnly: true, Secure: secure(r), SameSite: http.SameSiteStrictMode}
	if len(t) == 0 {
		c.MaxAge = -1
	} else {
		b, _ := json.Marshal(t)
		c.Value, c.MaxAge = base64.RawURLEncoding.EncodeToString(b), int(failureWindow/time.Second)
	}
	http.SetCookie(w, c)
}

func (h *Handler) revs() *Revocations {
	h.cmu.RLock()
	r := h.Revoked
	h.cmu.RUnlock()
	if r != nil {
		return r
	}
	h.cmu.Lock()
	defer h.cmu.Unlock()
	if h.Revoked == nil {
		h.Revoked = &Revocations{}
	}
	return h.Revoked
}

// Logout ends the session on every replica (its id goes on the sign-out
// list) and clears the cookie.
func (h *Handler) Logout(w http.ResponseWriter, r *http.Request) {
	if _, sessions := h.state(); sessions != nil {
		if c, err := r.Cookie(CookieName); err == nil {
			if s, ok := sessions.Parse(c.Value); ok && s.ID != "" {
				h.revs().Revoke(r.Context(), s.ID, s.Expires)
				slog.Info("signed out", "user", s.User)
			}
		}
	}
	http.SetCookie(w, &http.Cookie{Name: CookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: secure(r), SameSite: http.SameSiteStrictMode})
	w.WriteHeader(http.StatusNoContent)
}

// Session returns the caller's session, if any.
func (h *Handler) Session(r *http.Request) (*Session, bool) {
	_, sessions := h.state()
	if sessions == nil {
		return nil, false
	}
	c, err := r.Cookie(CookieName)
	if err != nil {
		return nil, false
	}
	s, ok := sessions.Parse(c.Value)
	if !ok {
		return nil, false
	}
	rv := h.revs()
	if rv.IsRevoked(s.ID) {
		return nil, false
	}
	if s.Admin {
		// Group membership is checked at sign-in; the admin flag lasts the
		// whole session (Gilad 2026-12-09: no 15-minute edit window).
		// Sessions from before session ids have no issue time: not admin.
		switch {
		case s.Issued == 0:
			s.Admin, s.AdminEnded = false, "Sign out and sign in again to change settings."
		case !rv.Fresh():
			s.Admin, s.AdminEnded = false, "Settings cannot be changed now: this pod cannot read the sign-out list (Kubernetes API). Try again in a minute."
		}
	}
	return s, true
}

// Me answers who is signed in.
func (h *Handler) Me(w http.ResponseWriter, r *http.Request) {
	if !h.On() {
		writeJSON(w, http.StatusOK, map[string]any{"auth": false})
		return
	}
	s, ok := h.Session(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"auth": true})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"auth": true, "user": s.User, "name": s.Name, "admin": s.Admin, "expires": strconv.FormatInt(s.Expires, 10)})
}

// WebhookPath is Grafana's webhook contact point: it carries its own token
// (api.incidents.webhook_token_file), not a sign-in.
const WebhookPath = "/api/alerts/grafana"

// Guard requires a session for /api/ except sign-in itself and the Grafana
// webhook. The UI files, /healthz and /metrics stay open (the UI shows its sign-in page).
func (h *Handler) Guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if h.On() && strings.HasPrefix(p, "/api/") && p != "/api/login" && p != "/api/logout" && p != "/api/me" && p != WebhookPath {
			if _, ok := h.Session(r); !ok {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "sign in"})
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
