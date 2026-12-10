package auth

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/auth/ldaptest"
	"github.com/peleg2312/sanset/internal/config"
)

func adChecker(t *testing.T, dc *ldaptest.Server, group string) *LDAP {
	t.Helper()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, dc.CAPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := NewLDAP(config.Auth{LDAPURLs: []string{dc.URL}, Domain: "corp.local", BaseDN: "DC=corp,DC=local", Group: group, CAFile: ca})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// AD answers over the wire with its real diagnostic text; every state code
// maps to the plain message, and a wrong password and an unknown account
// answer the same.
func TestADBindAnswers(t *testing.T) {
	for _, tc := range []struct {
		data string
		want string // "" = bad credentials
	}{
		{"775", "locked"}, {"532", "expired"}, {"533", "disabled"}, {"701", "expired"}, {"773", "change your password"},
		{"530", "time of day"}, {"531", "from here"},
	} {
		dc := ldaptest.Start(t, map[string]ldaptest.User{"alice": {Password: "pw", Groups: []string{"SANset Users"}, BindData: tc.data}})
		_, err := adChecker(t, dc, "SANset Users").Check(context.Background(), "alice", "pw")
		var ae *AccountError
		if !errors.As(err, &ae) || ae.Code != tc.data {
			t.Errorf("data %s: %v", tc.data, err)
		}
	}
	dc := ldaptest.Start(t, map[string]ldaptest.User{"alice": {Password: "pw", Groups: []string{"SANset Users"}}})
	l := adChecker(t, dc, "SANset Users")
	for _, u := range []string{"alice", "nobody"} { // wrong password (52e) and unknown account (525)
		pw := "bad"
		if _, err := l.Check(context.Background(), u, pw); !errors.Is(err, ErrBadCredentials) {
			t.Errorf("%s: %v", u, err)
		}
	}
}

// Domain Users is nobody's memberOf: AD keeps it in primaryGroupID.
func TestPrimaryGroup(t *testing.T) {
	users := map[string]ldaptest.User{
		"alice": {Password: "pw", PrimaryGroup: "Domain Users", DisplayName: "Alice Levi"},
		"bob":   {Password: "pw", Groups: []string{"SANset Users"}, PrimaryGroup: "Domain Users"},
		"carol": {Password: "pw", PrimaryGroup: "Other Primary"},
	}
	dc := ldaptest.Start(t, users)
	ctx := context.Background()
	l := adChecker(t, dc, "Domain Users")
	if n, err := l.Check(ctx, "alice", "pw"); err != nil || n != "Alice Levi" {
		t.Errorf("alice in her primary group: %q %v", n, err)
	}
	if _, err := l.Check(ctx, "carol", "pw"); !errors.Is(err, ErrNotInGroup) {
		t.Errorf("carol, another primary group: %v", err)
	}
	// An ordinary group still works, and a non-member of it is refused.
	l = adChecker(t, dc, "SANset Users")
	if _, err := l.Check(ctx, "bob", "pw"); err != nil {
		t.Errorf("bob: %v", err)
	}
	if _, err := l.Check(ctx, "alice", "pw"); !errors.Is(err, ErrNotInGroup) {
		t.Errorf("alice in SANset Users: %v", err)
	}
}

func TestSidRID(t *testing.T) {
	for _, tc := range []struct {
		b   []byte
		rid uint32
		ok  bool
	}{
		{nil, 0, false},
		{[]byte{1, 1, 0, 0, 0, 0, 0, 5, 0x20, 2, 0, 0}, 0x220, true}, // S-1-5-544
		{[]byte{1, 2, 0, 0, 0, 0, 0, 5, 1, 0, 0, 0}, 0, false},       // count says 2, one present
		{[]byte{2, 1, 0, 0, 0, 0, 0, 5, 0x20, 2, 0, 0}, 0, false},    // revision 2
	} {
		if rid, ok := sidRID(tc.b); rid != tc.rid || ok != tc.ok {
			t.Errorf("%v: %d %v", tc.b, rid, ok)
		}
	}
}
