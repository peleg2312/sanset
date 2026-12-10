package auth

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/go-ldap/ldap/v3"

	"github.com/peleg2312/sanset/internal/config"
)

// groupsDC: alice (password "pw") is in the groups of member (by DN, nested
// counted by the DC); names resolve through dns (name -> DN; missing: not found).
type groupsDC struct {
	member map[string]bool
	dns    map[string][]string
	binds  []string
	nb     string // nETBIOSName of the domain
}

func (d *groupsDC) Bind(u, pw string) error {
	d.binds = append(d.binds, u)
	if pw != "pw" {
		return ldap.NewError(ldap.LDAPResultInvalidCredentials, errors.New("bad"))
	}
	return nil
}
func (d *groupsDC) Close() error { return nil }
func (d *groupsDC) Search(r *ldap.SearchRequest) (*ldap.SearchResult, error) {
	alice := ldap.NewEntry("CN=Alice,DC=corp,DC=local", map[string][]string{"displayName": {"Alice"}, "sAMAccountName": {"alice"}, "userPrincipalName": {"alice@corp.local"}})
	switch {
	case r.BaseDN == "":
		return &ldap.SearchResult{Entries: []*ldap.Entry{ldap.NewEntry("", map[string][]string{"configurationNamingContext": {"CN=Configuration,DC=corp,DC=local"}})}}, nil
	case strings.Contains(r.Filter, "crossRef"):
		if d.nb == "" || !strings.Contains(r.Filter, "nCName=DC=corp,DC=local") {
			return &ldap.SearchResult{}, nil
		}
		return &ldap.SearchResult{Entries: []*ldap.Entry{ldap.NewEntry("CN=CORP,CN=Partitions", map[string][]string{"nETBIOSName": {d.nb}})}}, nil
	case strings.Contains(r.Filter, "objectClass=group"):
		for name, dns := range d.dns {
			if strings.Contains(r.Filter, "(cn="+name+")") {
				var es []*ldap.Entry
				for _, dn := range dns {
					es = append(es, ldap.NewEntry(dn, nil))
				}
				return &ldap.SearchResult{Entries: es}, nil
			}
		}
		return &ldap.SearchResult{}, nil
	case strings.Contains(r.Filter, "memberOf"):
		for g, ok := range d.member {
			if ok && strings.Contains(r.Filter, nestedMember+":="+g+")") {
				return &ldap.SearchResult{Entries: []*ldap.Entry{alice}}, nil
			}
		}
		return &ldap.SearchResult{}, nil
	case strings.Contains(r.Filter, "alice"):
		return &ldap.SearchResult{Entries: []*ldap.Entry{alice}}, nil
	}
	return &ldap.SearchResult{}, nil
}

func groupsLDAP(d *groupsDC, a config.Auth) *LDAP {
	a.LDAPURLs, a.Domain, a.BaseDN = []string{"ldaps://dc1:636"}, "corp.local", "DC=corp,DC=local"
	l, _ := NewLDAP(a)
	l.dial = func(context.Context, string) (conn, error) { return d, nil }
	return l
}

func TestAnyAllowedGroupSignsIn(t *testing.T) {
	const ops, dba, adm = "CN=Ops,DC=corp,DC=local", "CN=DBA,DC=corp,DC=local", "CN=Adm,DC=corp,DC=local"
	dns := map[string][]string{"Ops": {ops}, "DBA": {dba}, "Adm": {adm}, "Twice": {ops, dba}}
	for _, tc := range []struct {
		name   string
		a      config.Auth
		member []string
		ok     bool
		admin  bool
		err    error
	}{
		{"old single group", config.Auth{Group: "Ops"}, []string{ops}, true, false, nil},
		{"second group", config.Auth{Group: "Ops", Groups: []string{"DBA"}}, []string{dba}, true, false, nil},
		{"groups only", config.Auth{Groups: []string{"Ops", dba}}, []string{dba}, true, false, nil},
		{"in none", config.Auth{Group: "Ops", Groups: []string{"DBA"}}, nil, false, false, ErrNotInGroup},
		{"missing group skipped", config.Auth{Groups: []string{"Gone", "DBA"}}, []string{dba}, true, false, nil},
		{"missing and not in other", config.Auth{Groups: []string{"Gone", "DBA"}}, nil, false, false, ErrNotInGroup},
		{"ambiguous skipped", config.Auth{Groups: []string{"Twice", "Ops"}}, []string{ops}, true, false, nil},
		{"only ambiguous", config.Auth{Groups: []string{"Twice"}}, []string{ops}, false, false, ErrGroupAmbiguous},
		{"only missing", config.Auth{Groups: []string{"Gone"}}, []string{ops}, false, false, ErrGroupNotFound},
		{"second admin group", config.Auth{Group: "Ops", AdminGroup: "DBA", AdminGroups: []string{"Adm"}}, []string{ops, adm}, true, true, nil},
		{"no admin group matches", config.Auth{Group: "Ops", AdminGroups: []string{"DBA", "Adm"}}, []string{ops}, true, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &groupsDC{member: map[string]bool{}, dns: dns}
			for _, m := range tc.member {
				d.member[m] = true
			}
			_, admin, err := groupsLDAP(d, tc.a).CheckRoles(context.Background(), "alice", "pw")
			if tc.ok != (err == nil) || admin != tc.admin || tc.err != nil && !errors.Is(err, tc.err) {
				t.Errorf("admin %v err %v", admin, err)
			}
		})
	}
}

func TestGroupListAndValidate(t *testing.T) {
	a := config.Auth{Group: " Ops ", Groups: []string{"ops", "", "DBA", "CN=X,DC=c"}}
	if got := strings.Join(a.AllowedGroups(), "|"); got != "Ops|DBA|CN=X,DC=c" {
		t.Error(got)
	}
	c, err := config.Parse([]byte("api:\n  auth:\n    ldap_urls: [ldaps://dc1:636]\n    domain: corp.local\n    groups: [Ops, DBA]\n    admin_groups: [Adm]\n    insecure_skip_verify: true\n    session_key_file: /k\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.API.Auth.AllowedGroups()) != 2 || c.API.Auth.AdminGroupList()[0] != "Adm" {
		t.Fatalf("%+v", c.API.Auth)
	}
	if _, err := config.Parse([]byte("api:\n  auth:\n    ldap_urls: [ldaps://dc1:636]\n    domain: corp.local\n    insecure_skip_verify: true\n    session_key_file: /k\n")); err == nil {
		t.Error("no group at all was accepted")
	}
}

func TestPlainUsernameBindsWithShortDomain(t *testing.T) {
	const ops = "CN=Ops,DC=corp,DC=local"
	// Set in config: plain names bind as CORP\user from the first sign-in.
	d := &groupsDC{member: map[string]bool{ops: true}}
	l := groupsLDAP(d, config.Auth{Group: ops, NetBIOS: "CORP"})
	for _, u := range []string{"alice", `CORP\alice`, `corp\alice`} {
		if _, err := l.Check(context.Background(), u, "pw"); err != nil {
			t.Fatalf("%s: %v", u, err)
		}
	}
	if d.binds[0] != `CORP\alice` || d.binds[1] != `CORP\alice` || d.binds[2] != `corp\alice` {
		t.Errorf("binds %v", d.binds)
	}
	// Not set: learned from AD at the first sign-in; the short name differs
	// from the domain's first label (MAOF vs corp.local).
	d = &groupsDC{member: map[string]bool{ops: true}, nb: "MAOF"}
	l = groupsLDAP(d, config.Auth{Group: ops})
	for _, u := range []string{`MAOF\alice`, "alice", "alice@corp.local"} {
		if _, err := l.Check(context.Background(), u, "pw"); err != nil {
			t.Fatalf("%s: %v", u, err)
		}
	}
	if strings.Join(d.binds, " ") != `MAOF\alice MAOF\alice alice@corp.local` {
		t.Errorf("binds %v", d.binds)
	}
	// MAOF\ is now this domain, not another one for the Global Catalog.
	if lg, _ := l.login(`MAOF\alice`); lg.netbios != "" {
		t.Errorf("own short name treated as another domain: %+v", lg)
	}
}
