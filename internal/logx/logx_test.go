package logx

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRedact(t *testing.T) {
	const secret = "S3cr3tValue-123"
	tests := []struct{ name, in string }{
		{"userinfo", `Get "https://admin:` + secret + `@unisphere.example:8443/univmax/restapi/version": dial tcp: refused`},
		{"token only userinfo", "https://" + secret + "@gitlab.example/x.git"},
		{"query token", "GET /api/v1/query?token=" + secret + "&step=60: 500"},
		{"query password", "http://h/login?user=a&password=" + secret},
		{"access_token", "refresh failed access_token=" + secret + " expired"},
		{"bearer", "401 for Bearer " + secret},
		{"authorization header", "Authorization: Basic " + secret},
		{"header map dump", `map[Authorization:[Bearer ` + secret + `] Accept:[application/json]]`},
		{"cookie", "Cookie: session=" + secret + "; other=1"},
		{"set-cookie", "Set-Cookie: JSESSIONID=" + secret + "; Path=/"},
		{"json body", `{"username":"svc","password":"` + secret + `"}`},
		{"json token", `answer {"access_token": "` + secret + `","expires_in":3600}`},
		{"pem", "-----BEGIN RSA PRIVATE KEY-----\n" + secret + "\n-----END RSA PRIVATE KEY-----"},
		{"x-api-key", "x-api-key=" + secret},
	}
	for _, tc := range tests {
		if got := Redact(tc.in); strings.Contains(got, secret) {
			t.Errorf("%s: secret survives: %q", tc.name, got)
		}
	}
	keep := []string{
		"unisphere: array 000197900123 volumes 4521 of 4521",
		`GET /api/v1/query_range?query=up&step=60: 200`,
		"basic checks passed; key=vm01 shrink 10 -> 9",
		"https://unisphere.example:8443/univmax/restapi/version",
		"sign-in refused user=jdoe reason=bad credentials",
	}
	for _, in := range keep {
		if got := Redact(in); got != in {
			t.Errorf("changed %q -> %q", in, got)
		}
	}
}

// The test the brief asks for: every way a secret can reach a log call comes
// out clean on the wire, in JSON and in text.
func TestLoggerNeverWritesSecret(t *testing.T) {
	const secret = "hunter2-LDAP-pw"
	for _, format := range []string{"json", "text"} {
		var buf bytes.Buffer
		lg := New(&buf, func(k string) string {
			if k == "SANSET_LOG_FORMAT" {
				return format
			}
			return ""
		})
		u, _ := url.Parse("https://svc:" + secret + "@mds1.example/ins")
		_, uerr := (&url.URL{Scheme: "https", Host: "h", Path: "/p", RawQuery: "token=" + secret}).Parse("")
		_ = uerr
		lg.Error("auth: domain controller unreachable", "url", "ldaps://cn=svc:"+secret+"@dc1.example", "err", errors.New(`Get "https://svc:`+secret+`@dc1/x?password=`+secret+`": EOF`))
		lg.Warn("config rejected: bind_password="+secret+" url=https://u:"+secret+"@h", "password", secret, "api_token", secret)
		lg.With("authorization", "Bearer "+secret).Info("scrape", "u", u, "nested", slog.GroupValue(slog.String("cookie", secret), slog.String("x", "password="+secret+" token="+secret)))
		lg.Info("headers", "dump", fmt.Sprint(map[string][]string{"Authorization": {"Bearer " + secret}}))
		if strings.Contains(buf.String(), secret) {
			t.Fatalf("%s: secret in log output:\n%s", format, buf.String())
		}
		if !strings.Contains(buf.String(), "domain controller unreachable") {
			t.Fatalf("%s: line missing:\n%s", format, buf.String())
		}
	}
}

func TestFormatAndLevel(t *testing.T) {
	var buf bytes.Buffer
	lg := New(&buf, func(k string) string {
		return map[string]string{"SANSET_LOG_FORMAT": "text", "SANSET_LOG_LEVEL": "warn"}[k]
	})
	lg.Info("quiet")
	lg.Warn("loud")
	out := buf.String()
	if strings.Contains(out, "quiet") || !strings.Contains(out, "msg=loud") {
		t.Fatalf("level/format: %q", out)
	}
	buf.Reset()
	lg = New(&buf, func(string) string { return "" })
	lg.Info("x")
	if !strings.HasPrefix(buf.String(), "{") {
		t.Fatalf("default is JSON: %q", buf.String())
	}
	if Level("DEBUG") != slog.LevelDebug || Level("nonsense") != slog.LevelInfo {
		t.Fatal("level names")
	}
}

func TestRepeatedLinesAreSummarised(t *testing.T) {
	var buf bytes.Buffer
	now := time.Date(2026, 12, 9, 3, 0, 0, 0, time.UTC)
	lg := NewWith(&buf, func(string) string { return "" }, Options{Burst: 2, Window: time.Minute, Now: func() time.Time { return now }})
	for i := 0; i < 1000; i++ { // a source down: one call every few seconds
		lg.Warn("harvest exporter", "err", errors.New("dial tcp 10.0.0.9:12990: connection refused"))
	}
	lg.Warn("harvest exporter", "err", errors.New("a different failure"))
	if n := strings.Count(buf.String(), "\n"); n != 3 {
		t.Fatalf("%d lines in the first window, want 2 + the different one:\n%s", n, buf.String())
	}
	now = now.Add(61 * time.Second)
	buf.Reset()
	lg.Warn("harvest exporter", "err", errors.New("dial tcp 10.0.0.9:12990: connection refused"))
	if !strings.Contains(buf.String(), `"repeated_since_last":998`) {
		t.Fatalf("next window must say how many were held back:\n%s", buf.String())
	}
	// different sources are different lines
	buf.Reset()
	for _, s := range []string{"a", "b", "c", "d", "e"} {
		lg.Warn("unisphere busy", "source", s)
		lg.Warn("unisphere busy", "source", s)
	}
	if n := strings.Count(buf.String(), "\n"); n != 10 {
		t.Fatalf("per-source lines were merged: %d", n)
	}
	// debug is never limited
	buf.Reset()
	lg2 := NewWith(&buf, func(k string) string {
		if k == "SANSET_LOG_LEVEL" {
			return "debug"
		}
		return ""
	}, Options{Burst: 1})
	for i := 0; i < 5; i++ {
		lg2.Debug("d")
	}
	if strings.Count(buf.String(), "\n") != 5 {
		t.Fatal("debug limited")
	}
}

// lockedBuf is a bytes.Buffer safe to read while a goroutine logs into it.
type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuf) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

func TestGoRecovers(t *testing.T) {
	var buf lockedBuf
	old := slog.Default()
	slog.SetDefault(New(&buf, func(string) string { return "" }))
	defer slog.SetDefault(old)
	done := make(chan struct{})
	Go("test-task", func() {
		defer close(done)
		panic("token=abc12345 broke")
	})
	<-done
	var out string
	for i := 0; i < 100; i++ { // the panic is logged after close(done)
		if out = buf.String(); strings.Contains(out, "stack") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(out, "test-task") || !strings.Contains(out, "stack") || strings.Contains(out, "abc12345") {
		t.Fatalf("%s", out)
	}
}
