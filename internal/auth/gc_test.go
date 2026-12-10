package auth

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-ldap/ldap/v3"

	"github.com/peleg2312/sanset/internal/auth/ldaptest"
	"github.com/peleg2312/sanset/internal/config"
)

var (
	sidOK    = []byte{1, 1, 0, 0, 0, 0, 0, 5, 0x20, 2, 0, 0}
	sidOther = []byte{1, 1, 0, 0, 0, 0, 0, 5, 0x21, 2, 0, 0}
)

// gcFake is a Global Catalog with users of corp2.example.com. A DC of
// corp.local (dcFake) knows none of them.
type gcFake struct {
	binds     []string
	tokenSIDs [][]byte
	users     []*ldap.Entry
	dups      bool
	searched  int
}

func (g *gcFake) Bind(user, pw string) error {
	g.binds = append(g.binds, user)
	if pw != "pw" {
		return ldap.NewError(ldap.LDAPResultInvalidCredentials, errors.New("data 52e"))
	}
	return nil
}

func (g *gcFake) Search(r *ldap.SearchRequest) (*ldap.SearchResult, error) {
	g.searched++
	switch {
	case r.Scope == ldap.ScopeBaseObject && r.BaseDN != "" && strings.Contains(r.Filter, "objectClass=group"):
		e := ldap.NewEntry(r.BaseDN, nil)
		e.Attributes = append(e.Attributes, &ldap.EntryAttribute{Name: "objectSid", ByteValues: [][]byte{sidOK}})
		return &ldap.SearchResult{Entries: []*ldap.Entry{e}}, nil
	case strings.Contains(r.Filter, "objectClass=group"):
		e := ldap.NewEntry("CN=SANset Users,OU=G,DC=corp2,DC=example,DC=com", nil)
		e.Attributes = append(e.Attributes, &ldap.EntryAttribute{Name: "objectSid", ByteValues: [][]byte{sidOK}})
		return &ldap.SearchResult{Entries: []*ldap.Entry{e}}, nil
	case r.Scope == ldap.ScopeBaseObject: // the token of the account
		e := ldap.NewEntry(r.BaseDN, nil)
		e.Attributes = append(e.Attributes, &ldap.EntryAttribute{Name: "tokenGroups", ByteValues: g.tokenSIDs})
		return &ldap.SearchResult{Entries: []*ldap.Entry{e}}, nil
	}
	var out []*ldap.Entry
	for _, u := range g.users {
		if strings.Contains(r.Filter, u.GetAttributeValue("userPrincipalName")) || strings.Contains(r.Filter, "(sAMAccountName="+u.GetAttributeValue("sAMAccountName")+")") {
			out = append(out, u)
		}
	}
	return &ldap.SearchResult{Entries: out}, nil
}
func (g *gcFake) Close() error { return nil }

// dcFake is the DC of corp.local: accepts the password, has no such account
// and no such group under its base_dn.
type dcFake struct{ gcFake }

func (d *dcFake) Search(r *ldap.SearchRequest) (*ldap.SearchResult, error) {
	d.searched++
	return &ldap.SearchResult{}, nil
}

func user(dn, sam, upn string) *ldap.Entry {
	return ldap.NewEntry(dn, map[string][]string{"sAMAccountName": {sam}, "userPrincipalName": {upn}, "displayName": {"Bob " + dn[:6]}})
}

func gcChecker(dc, gc conn, gcURLs []string) *LDAP {
	l, _ := NewLDAP(config.Auth{LDAPURLs: []string{"ldaps://dc1:636"}, GCURLs: gcURLs, Domain: "corp.local", BaseDN: "DC=corp,DC=local", Group: "SANset Users", AdminGroup: "SANset Users"})
	l.dial = func(ctx context.Context, url string) (conn, error) {
		if url == "ldaps://gc:3269" {
			return gc, nil
		}
		return dc, nil
	}
	return l
}

func TestGlobalCatalogUsersOfAnotherDomain(t *testing.T) {
	bob := user("CN=Bob,OU=P,DC=corp2,DC=example,DC=com", "bob", "bob@corp2.example.com")
	for _, tc := range []struct {
		name  string
		login string
		sids  [][]byte
		users []*ldap.Entry
		want  error // nil = signed in
		bind  string
	}{
		{"UPN of another domain, in the group (universal group of the forest)", "bob@corp2.example.com", [][]byte{sidOther, sidOK}, []*ldap.Entry{bob}, nil, "bob@corp2.example.com"},
		{"DOMAIN\\user of another domain", `CORP2\bob`, [][]byte{sidOK}, []*ldap.Entry{bob}, nil, `CORP2\bob`},
		{"not in the group", "bob@corp2.example.com", [][]byte{sidOther}, []*ldap.Entry{bob}, ErrNotInGroup, ""},
		{"no account in the forest", "bob@corp2.example.com", [][]byte{sidOK}, nil, ErrNotInGroup, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dc, gc := &dcFake{}, &gcFake{tokenSIDs: tc.sids, users: tc.users}
			l := gcChecker(dc, gc, []string{"ldaps://gc:3269"})
			name, err := l.Check(context.Background(), tc.login, "pw")
			if !errors.Is(err, tc.want) || (tc.want == nil && name == "") {
				t.Fatalf("%q %v, want %v", name, err, tc.want)
			}
			if tc.bind != "" && gc.binds[0] != tc.bind {
				t.Errorf("GC bind %v", gc.binds)
			}
		})
	}
}

func TestGlobalCatalogAmbiguousAndOff(t *testing.T) {
	a := user("CN=A,DC=corp2,DC=example,DC=com", "bob", "bob@corp2.example.com")
	b := user("CN=B,DC=corp3,DC=example,DC=com", "bob", "bob@corp2.example.com")
	l := gcChecker(&dcFake{}, &gcFake{tokenSIDs: [][]byte{sidOK}, users: []*ldap.Entry{a, b}}, []string{"ldaps://gc:3269"})
	if _, err := l.Check(context.Background(), "bob@corp2.example.com", "pw"); err == nil || !strings.Contains(err.Error(), "more than one domain") {
		t.Errorf("two accounts for one UPN: %v", err)
	}
	// No gc_urls: behaviour as before, the Global Catalog is never asked.
	gc := &gcFake{tokenSIDs: [][]byte{sidOK}, users: []*ldap.Entry{a}}
	l = gcChecker(&dcFake{}, gc, nil)
	if _, err := l.Check(context.Background(), "bob@corp2.example.com", "pw"); !errors.Is(err, ErrGroupNotFound) {
		t.Errorf("one domain: %v", err)
	}
	if gc.searched != 0 || len(gc.binds) != 0 {
		t.Error("the global catalog was used without gc_urls")
	}
	// DOMAIN\user of the configured domain keeps its meaning without gc_urls;
	// another domain binds as typed (the DC or the GC found by itself finds it).
	for in, want := range map[string]string{`CORP\bob`: "bob@corp.local", `corp.local\bob`: "bob@corp.local", `CORP2\bob`: `CORP2\bob`} {
		if lg, _ := l.login(in); lg.bind != want {
			t.Errorf("%s: bind %q, want %q", in, lg.bind, want)
		}
	}
}

// A DC certificate with no SAN for the name: the error says so and names the
// fix; tls_server_name makes the same certificate pass. Verification is never off.
func TestDCCertificateNameHint(t *testing.T) {
	dc := ldaptest.Start(t, map[string]ldaptest.User{"alice": {Password: "pw", Groups: []string{"SANset Users"}}})
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, dc.CAPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(dc.URL, "ldaps://"))
	cfg := config.Auth{LDAPURLs: []string{"ldaps://localhost:" + port}, Domain: "corp.local", BaseDN: "DC=corp,DC=local", Group: "SANset Users", CAFile: ca}
	l, _ := NewLDAP(cfg)
	_, err := l.Check(context.Background(), "alice", "pw")
	if err == nil || !strings.Contains(err.Error(), "subject alternative name (SAN)") || !strings.Contains(err.Error(), "tls_server_name") {
		t.Fatalf("no plain SAN error: %v", err)
	}
	cfg.TLSServerName = "127.0.0.1" // the name that IS in the certificate's SAN
	l, _ = NewLDAP(cfg)
	if _, err := l.Check(context.Background(), "alice", "pw"); err != nil {
		t.Errorf("tls_server_name: %v", err)
	}
}
