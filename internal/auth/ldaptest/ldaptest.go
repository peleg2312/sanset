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
	Groups   []string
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
			code := uint16(ldap.LDAPResultInvalidCredentials)
			if u, ok := s.Users[strings.TrimSuffix(name, "@"+s.Domain)]; ok && pw != "" && u.Password == pw {
				code = ldap.LDAPResultSuccess
			}
			c.Write(result(id, ldap.ApplicationBindResponse, code).Bytes())
		case ldap.ApplicationSearchRequest:
			f, _ := ldap.DecompileFilter(op.Children[6])
			for _, dn := range s.search(f) {
				c.Write(entry(id, dn).Bytes())
			}
			c.Write(result(id, ldap.ApplicationSearchResultDone, ldap.LDAPResultSuccess).Bytes())
		default: // unbind or anything else
			return
		}
	}
}

func (s *Server) search(f string) []string {
	if strings.Contains(f, "objectClass=group") {
		m := reCN.FindStringSubmatch(f)
		for _, u := range s.Users {
			for _, g := range u.Groups {
				if m != nil && g == m[1] {
					return []string{GroupDN(g)}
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
	if sam == nil || memb == nil {
		return nil
	}
	if u, ok := s.Users[sam[1]]; ok {
		for _, g := range u.Groups {
			if GroupDN(g) == memb[1] {
				return []string{"CN=" + sam[1] + ",OU=People,DC=corp,DC=local"}
			}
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

func result(id int64, tag ber.Tag, code uint16) *ber.Packet {
	op := ber.Encode(ber.ClassApplication, ber.TypeConstructed, tag, nil, "")
	op.AppendChild(ber.NewInteger(ber.ClassUniversal, ber.TypePrimitive, ber.TagEnumerated, int64(code), ""))
	op.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, "", ""))
	op.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, "", ""))
	return envelope(id, op)
}

func entry(id int64, dn string) *ber.Packet {
	op := ber.Encode(ber.ClassApplication, ber.TypeConstructed, ldap.ApplicationSearchResultEntry, nil, "")
	op.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, dn, ""))
	op.AppendChild(ber.Encode(ber.ClassUniversal, ber.TypeConstructed, ber.TagSequence, nil, ""))
	return envelope(id, op)
}
