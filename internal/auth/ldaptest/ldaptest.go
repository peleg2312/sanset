// Package ldaptest is a tiny fake Active Directory for tests: an ldaps://
// server on 127.0.0.1 that answers simple binds and the two searches SANset
// makes (group by name, user in group through nesting). Test code only.
package ldaptest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	ber "github.com/go-asn1-ber/asn1-ber"
	"github.com/go-ldap/ldap/v3"
)

// User is one account: its password and the groups (names) it is in.
type User struct {
	Password string
	Groups   []string // member of, as memberOf (through nesting is not modelled: list them all)

	DisplayName  string // returned as displayName when set
	PrimaryGroup string // group name that is the primaryGroupID (AD does not list it in memberOf)
	// BindData, when set, makes a bind with the RIGHT password fail like AD
	// does for an account in a bad state: invalid credentials (49) with
	// "... AcceptSecurityContext error, data <BindData>, v4563" (775, 532,
	// 533, 701, 773, 530, 531). A wrong password always answers data 52e.
	BindData string
}

// Server is the fake DC.
type Server struct {
	URL    string // ldaps://127.0.0.1:port
	CAPEM  []byte // trust this to reach URL
	Domain string // corp.local
	Users  map[string]User

	mu    sync.Mutex
	binds []string // bind names seen
}

// ADMessage is the text AD puts in an invalid-credentials answer.
func ADMessage(data string) string {
	return "80090308: LdapErr: DSID-0C09044E, comment: AcceptSecurityContext error, data " + data + ", v4563"
}

// GroupRID is the relative id the fake gives a group (its SID ends with it).
func GroupRID(name string) uint32 {
	var h uint32 = 2166136261
	for _, b := range []byte(name) {
		h = (h ^ uint32(b)) * 16777619
	}
	return 1000 + h%100000
}

// groupSID is the binary objectSid (S-1-5-21-1-2-3-<rid>), little-endian as AD sends it.
func groupSID(name string) []byte {
	b := []byte{1, 5, 0, 0, 0, 0, 0, 5}
	for _, v := range []uint32{21, 1, 2, 3, GroupRID(name)} {
		b = append(b, byte(v), byte(v>>8), byte(v>>16), byte(v>>24))
	}
	return b
}

// GroupDN is the DN the fake gives a group name.
func GroupDN(name string) string { return "CN=" + name + ",OU=Groups,DC=corp,DC=local" }

// Start runs a fake DC (ldaps://) until the test ends.
func Start(t *testing.T, users map[string]User) *Server { return start(t, users, false) }

// StartPlain runs a fake DC on plain ldap://, no TLS at all.
func StartPlain(t *testing.T, users map[string]User) *Server { return start(t, users, true) }

func start(t *testing.T, users map[string]User, plain bool) *Server {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fake-dc"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	var ln net.Listener
	scheme := "ldaps://"
	if plain {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
		scheme = "ldap://"
	} else {
		ln, err = tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}})
	}
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{URL: scheme + ln.Addr().String(), Domain: "corp.local", Users: users,
		CAPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(c)
		}
	}()
	return s
}

// Binds is the bind names seen so far.
func (s *Server) Binds() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.binds...)
}

var (
	reCN   = regexp.MustCompile(`\(cn=([^)]*)\)`)
	reSAM  = regexp.MustCompile(`\(sAMAccountName=([^)]*)\)`)
	reUPN  = regexp.MustCompile(`\(userPrincipalName=([^)@]*)@([^)]*)\)`)
	reMemb = regexp.MustCompile(`\(memberOf:1\.2\.840\.113556\.1\.4\.1941:=([^)]*)\)`)
)

func (s *Server) serve(c net.Conn) {
	defer c.Close()
	for {
		p, err := ber.ReadPacket(c)
		if err != nil || len(p.Children) < 2 {
			return
		}
		id, _ := p.Children[0].Value.(int64)
		op := p.Children[1]
		switch op.Tag {
		case ldap.ApplicationBindRequest:
			name, _ := op.Children[1].Value.(string)
			pw := op.Children[2].Data.String()
			s.mu.Lock()
			s.binds = append(s.binds, name)
			s.mu.Unlock()
			code, msg := uint16(ldap.LDAPResultInvalidCredentials), ADMessage("52e")
			if u, ok := s.Users[strings.TrimSuffix(name, "@"+s.Domain)]; ok && pw != "" && u.Password == pw {
				code, msg = ldap.LDAPResultSuccess, ""
				if u.BindData != "" {
					code, msg = ldap.LDAPResultInvalidCredentials, ADMessage(u.BindData)
				}
			} else if !ok {
				msg = ADMessage("525") // no such user
			}
			c.Write(resultMsg(id, ldap.ApplicationBindResponse, code, msg).Bytes())
		case ldap.ApplicationSearchRequest:
			f, _ := ldap.DecompileFilter(op.Children[6])
			base, _ := op.Children[0].Value.(string)
			scope, _ := op.Children[1].Value.(int64)
			for _, e := range s.search(f, base, int(scope)) {
				c.Write(entry(id, e).Bytes())
			}
			c.Write(result(id, ldap.ApplicationSearchResultDone, ldap.LDAPResultSuccess).Bytes())
		default: // unbind or anything else
			return
		}
	}
}

// ent is one answered entry.
type ent struct {
	dn    string
	attrs map[string][][]byte
}

// reMembOf is the memberOf part of a filter, to carry over to another search.
func reMembOf(f string) string {
	if m := reMemb.FindString(f); m != "" {
		return m
	}
	return ""
}

func (s *Server) search(f, base string, scope int) []ent {
	if scope == ldap.ScopeBaseObject && strings.HasPrefix(base, "CN=") && strings.HasSuffix(base, ",OU=People,DC=corp,DC=local") {
		// one account by DN (membership of the account that was bound)
		name := strings.TrimSuffix(strings.TrimPrefix(base, "CN="), ",OU=People,DC=corp,DC=local")
		if _, ok := s.Users[name]; !ok {
			return nil
		}
		return s.search("(sAMAccountName="+name+")"+reMembOf(f), "", ldap.ScopeWholeSubtree)
	}
	if scope == ldap.ScopeBaseObject { // a group asked by DN: its objectSid
		for _, u := range s.Users {
			for _, g := range append([]string{u.PrimaryGroup}, u.Groups...) {
				if g != "" && GroupDN(g) == base {
					return []ent{{dn: base, attrs: map[string][][]byte{"objectSid": {groupSID(g)}}}}
				}
			}
		}
		return nil
	}
	if strings.Contains(f, "objectClass=group") {
		m := reCN.FindStringSubmatch(f)
		for _, u := range s.Users {
			for _, g := range append([]string{u.PrimaryGroup}, u.Groups...) {
				if m != nil && g != "" && g == m[1] {
					return []ent{{dn: GroupDN(g)}}
				}
			}
		}
		return nil
	}
	sam, memb := reSAM.FindStringSubmatch(f), reMemb.FindStringSubmatch(f)
	// A UPN in the server's domain finds the same account.
	if upn := reUPN.FindStringSubmatch(f); sam == nil && upn != nil && upn[2] == s.Domain {
		sam = upn[:2]
	}
	if sam == nil {
		return nil
	}
	u, ok := s.Users[sam[1]]
	if !ok {
		return nil
	}
	e := ent{dn: "CN=" + sam[1] + ",OU=People,DC=corp,DC=local", attrs: map[string][][]byte{"sAMAccountName": {[]byte(sam[1])},
		"userPrincipalName": {[]byte(sam[1] + "@" + s.Domain)}}}
	if u.DisplayName != "" {
		e.attrs["displayName"] = [][]byte{[]byte(u.DisplayName)}
	}
	if u.PrimaryGroup != "" {
		e.attrs["primaryGroupID"] = [][]byte{[]byte(strconv.FormatUint(uint64(GroupRID(u.PrimaryGroup)), 10))}
	}
	if memb == nil {
		return []ent{e} // the user alone, as the primary group check asks
	}
	for _, g := range u.Groups {
		if GroupDN(g) == memb[1] {
			return []ent{e}
		}
	}
	return nil
}

func envelope(id int64, op *ber.Packet) *ber.Packet {
	p := ber.Encode(ber.ClassUniversal, ber.TypeConstructed, ber.TagSequence, nil, "")
	p.AppendChild(ber.NewInteger(ber.ClassUniversal, ber.TypePrimitive, ber.TagInteger, id, ""))
	p.AppendChild(op)
	return p
}

func result(id int64, tag ber.Tag, code uint16) *ber.Packet { return resultMsg(id, tag, code, "") }

func resultMsg(id int64, tag ber.Tag, code uint16, msg string) *ber.Packet {
	op := ber.Encode(ber.ClassApplication, ber.TypeConstructed, tag, nil, "")
	op.AppendChild(ber.NewInteger(ber.ClassUniversal, ber.TypePrimitive, ber.TagEnumerated, int64(code), ""))
	op.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, "", ""))
	op.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, msg, ""))
	return envelope(id, op)
}

func entry(id int64, e ent) *ber.Packet {
	op := ber.Encode(ber.ClassApplication, ber.TypeConstructed, ldap.ApplicationSearchResultEntry, nil, "")
	op.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, e.dn, ""))
	attrs := ber.Encode(ber.ClassUniversal, ber.TypeConstructed, ber.TagSequence, nil, "")
	for name, vals := range e.attrs {
		a := ber.Encode(ber.ClassUniversal, ber.TypeConstructed, ber.TagSequence, nil, "")
		a.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, name, ""))
		set := ber.Encode(ber.ClassUniversal, ber.TypeConstructed, ber.TagSet, nil, "")
		for _, v := range vals {
			set.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, string(v), ""))
		}
		a.AppendChild(set)
		attrs.AppendChild(a)
	}
	op.AppendChild(attrs)
	return envelope(id, op)
}
