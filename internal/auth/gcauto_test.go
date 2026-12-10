package auth

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/go-ldap/ldap/v3"

	"github.com/peleg2312/sanset/internal/config"
)

// dcRoot is a DC of corp.local that answers its rootDSE and nothing else.
type dcRoot struct {
	dcFake
	gcReady string
}

func (d *dcRoot) Search(r *ldap.SearchRequest) (*ldap.SearchResult, error) {
	d.searched++
	if r.BaseDN == "" && r.Scope == ldap.ScopeBaseObject {
		e := ldap.NewEntry("", map[string][]string{"rootDomainNamingContext": {"DC=example,DC=com"}, "dnsHostName": {"dc1.corp.local"}, "isGlobalCatalogReady": {d.gcReady}})
		return &ldap.SearchResult{Entries: []*ldap.Entry{e}}, nil
	}
	return &ldap.SearchResult{}, nil
}

func autoChecker(dc *dcRoot, gc conn, base, group string, dials *[]string) *LDAP {
	l, _ := NewLDAP(config.Auth{LDAPURLs: []string{"ldaps://dc1:636"}, Domain: "corp.local", BaseDN: base, Group: group})
	l.dial = func(ctx context.Context, url string) (conn, error) {
		*dials = append(*dials, url)
		switch url {
		case "ldaps://dc1:636":
			return dc, nil
		case "ldaps://dc1.corp.local:3269", "ldaps://dc1:3269":
			if gc == nil {
				return nil, errors.New("connection refused")
			}
			return gc, nil
		}
		return nil, errors.New("unexpected " + url)
	}
	return l
}

func TestGlobalCatalogFoundWithoutConfig(t *testing.T) {
	bob := user("CN=Bob,OU=P,DC=corp2,DC=example,DC=com", "bob", "bob@corp2.example.com")
	const grpDN = "CN=SANset Users,OU=G,DC=corp2,DC=example,DC=com"
	for _, tc := range []struct {
		name    string
		login   string
		base    string
		group   string
		gc      conn
		want    error
		dials   int // dials of the GC candidates (not the DC)
		fromGC  bool
		errPart string
	}{
		{"another UPN suffix", "bob@corp2.example.com", "DC=corp,DC=local", grpDN, &gcFake{tokenSIDs: [][]byte{sidOK}, users: []*ldap.Entry{bob}}, nil, 1, true, ""},
		{"DOMAIN\\user of another domain", `CORP2\bob`, "DC=corp,DC=local", grpDN, &gcFake{tokenSIDs: [][]byte{sidOK}, users: []*ldap.Entry{bob}}, nil, 1, true, ""},
		{"group of another domain, by name", "bob@corp2.example.com", "DC=corp,DC=local", "SANset Users", &gcFake{tokenSIDs: [][]byte{sidOK}, users: []*ldap.Entry{bob}}, nil, 1, true, ""},
		{"not in the group", "bob@corp2.example.com", "DC=corp,DC=local", grpDN, &gcFake{tokenSIDs: [][]byte{sidOther}, users: []*ldap.Entry{bob}}, ErrNotInGroup, 1, false, ""},
		{"no Global Catalog on the DC: the DC's own answer", "bob@corp2.example.com", "DC=corp,DC=local", grpDN, nil, ErrNotInGroup, 2, false, ""},
		{"base_dn is an OU: a plain name outside it is not sent to the GC", "bob", "OU=SAN,DC=corp,DC=local", grpDN, &gcFake{tokenSIDs: [][]byte{sidOK}, users: []*ldap.Entry{bob}}, ErrNotInGroup, 0, false, ""},
		{"base_dn is an OU: another UPN suffix still is", "bob@corp2.example.com", "OU=SAN,DC=corp,DC=local", grpDN, &gcFake{tokenSIDs: [][]byte{sidOK}, users: []*ldap.Entry{bob}}, nil, 1, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var dials []string
			dc := &dcRoot{gcReady: "TRUE"}
			l := autoChecker(dc, tc.gc, tc.base, tc.group, &dials)
			name, err := l.Check(context.Background(), tc.login, "pw")
			if !errors.Is(err, tc.want) || (tc.want == nil && name == "") {
				t.Fatalf("%q %v, want %v", name, err, tc.want)
			}
			if n := len(dials) - 1; n != tc.dials {
				t.Errorf("GC dials %d (%v), want %d", n, dials, tc.dials)
			}
			if tc.fromGC && !strings.Contains(l.GCFound(), "ldaps://dc1.corp.local:3269") {
				t.Errorf("found %q", l.GCFound())
			}
		})
	}
}

// A GC that could not be reached is not tried again for every failed sign-in.
func TestGlobalCatalogNotFoundIsRemembered(t *testing.T) {
	var dials []string
	l := autoChecker(&dcRoot{gcReady: "TRUE"}, nil, "DC=corp,DC=local", "CN=G,DC=corp,DC=local", &dials)
	for i := 0; i < 3; i++ {
		if _, err := l.Check(context.Background(), "bob@corp2.example.com", "pw"); !errors.Is(err, ErrNotInGroup) {
			t.Fatal(err)
		}
	}
	gcDials := 0
	for _, d := range dials {
		if strings.Contains(d, ":3269") {
			gcDials++
		}
	}
	// dc1.corp.local and dc1, once each: the next two failures do not dial them.
	if gcDials != 2 {
		t.Errorf("GC dials %d: %v", gcDials, dials)
	}
}

// An account under base_dn signs in on the DC alone: no GC dial (one rootDSE
// read, once per pod, learns the domain's short name).
func TestOneDomainSuccessAsksNoOne(t *testing.T) {
	dc := newDCStub()
	var dials []string
	l, _ := NewLDAP(config.Auth{LDAPURLs: []string{"ldaps://dc1:636"}, Domain: "corp.local", BaseDN: "DC=corp,DC=local", Group: "CN=G,DC=corp,DC=local"})
	l.dial = func(ctx context.Context, url string) (conn, error) { dials = append(dials, url); return dc, nil }
	if _, err := l.Check(context.Background(), "alice", "pw"); err != nil {
		t.Fatal(err)
	}
	if len(dials) != 1 || dc.rootDSE > 1 {
		t.Errorf("dials %v, rootDSE reads %d", dials, dc.rootDSE)
	}
}

type dcStub struct{ rootDSE int }

func newDCStub() *dcStub                    { return &dcStub{} }
func (d *dcStub) Bind(string, string) error { return nil }
func (d *dcStub) Close() error              { return nil }
func (d *dcStub) Search(r *ldap.SearchRequest) (*ldap.SearchResult, error) {
	if r.BaseDN == "" {
		d.rootDSE++
	}
	e := ldap.NewEntry("CN=Alice,DC=corp,DC=local", map[string][]string{"sAMAccountName": {"alice"}, "displayName": {"Alice"}})
	return &ldap.SearchResult{Entries: []*ldap.Entry{e}}, nil
}
