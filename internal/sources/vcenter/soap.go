// Package vcenter reads one vCenter directly over its vSphere API (vim25
// SOAP at /sdk) with a read-only user: hourly inventory (hosts with their FC
// HBAs, LUNs and every path's state, VMs with their datastores and RDMs,
// datastores with their devices) written as a kuparashit-format export for
// the topology, and every 5 minutes VM and ESXi numbers (the series the
// Aria collector writes, plus CPU, memory and network) from the 20-second
// real-time samples (docs/vendor/vcenter.md).
//
// The SOAP client is hand-written on the standard library and sends only
// the read methods in readOps: one login per session (kept, logged out on
// stop), one container view per session, property reads with an explicit
// path list and paging, and performance queries in CSV form.
package vcenter

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/sched"
)

// SDKPath is the vSphere web services endpoint.
const SDKPath = "/sdk"

// readOps are the only methods the client sends. CreateContainerView makes a
// view object that lives in the session only (gone at logout); nothing on
// the vCenter changes.
var readOps = map[string]bool{
	"RetrieveServiceContent": true, "Login": true, "Logout": true, "CreateContainerView": true,
	"RetrievePropertiesEx": true, "ContinueRetrievePropertiesEx": true, "QueryPerf": true, "CurrentTime": true,
}

// LoginPause is how long a refused user name or password is not tried again
// (no AD lockout from our retries).
const LoginPause = 15 * time.Minute

// MaxAnswer caps one SOAP answer held in memory.
const MaxAnswer = 512 << 20

// Ref is a managed object reference.
type Ref struct {
	Type  string `xml:"type,attr"`
	Value string `xml:",chardata"`
}

func (r Ref) xml(tag string) string {
	return fmt.Sprintf("<%s type=%q>%s</%s>", tag, r.Type, html.EscapeString(r.Value), tag)
}

// About is the vCenter's product and API version.
type About struct {
	Name         string `xml:"name"`
	FullName     string `xml:"fullName"`
	Version      string `xml:"version"`
	Build        string `xml:"build"`
	APIType      string `xml:"apiType"`
	APIVersion   string `xml:"apiVersion"`
	InstanceUUID string `xml:"instanceUuid"`
}

// ServiceContent is what RetrieveServiceContent gives.
type ServiceContent struct {
	RootFolder        Ref   `xml:"rootFolder"`
	PropertyCollector Ref   `xml:"propertyCollector"`
	ViewManager       Ref   `xml:"viewManager"`
	About             About `xml:"about"`
	SessionManager    Ref   `xml:"sessionManager"`
	PerfManager       Ref   `xml:"perfManager"`
}

// Fault is a SOAP fault the vCenter answered.
type Fault struct {
	Op     string
	String string // faultstring
	Kind   string // the detail's type: NotAuthenticated, InvalidLogin, ...
}

func (f *Fault) Error() string {
	k := ""
	if f.Kind != "" {
		k = " (" + f.Kind + ")"
	}
	return fmt.Sprintf("vCenter %s: %s%s", f.Op, f.String, k)
}

// IsFault says whether err is a fault of one of the kinds.
func IsFault(err error, kinds ...string) bool {
	var f *Fault
	if !errors.As(err, &f) {
		return false
	}
	for _, k := range kinds {
		if strings.EqualFold(strings.TrimSuffix(f.Kind, "Fault"), k) {
			return true
		}
	}
	return false
}

// Client talks to one vCenter. Safe for concurrent use.
type Client struct {
	src  config.Source
	http *httpx.Client

	mu        sync.Mutex
	sc        *ServiceContent
	loggedIn  bool
	view      Ref // the session's container view; empty when none yet
	apiVer    string
	loginStop time.Time // refused credentials: no login before this
	loginErr  error
	logins    int
}

// New builds a client for a vcenter source.
func New(src config.Source, transport http.RoundTripper) (*Client, error) {
	jar, _ := cookiejar.New(nil)
	c := &Client{src: src}
	h, err := httpx.New(httpx.Options{
		BaseURL:            src.URL,
		CAFile:             src.CAFile,
		TLSServerName:      src.TLSServerName,
		InsecureSkipVerify: src.InsecureSkipVerify,
		LegacyTLS:          src.TLSLegacy,
		Budget:             sched.NewBudget(src.Budget.MaxSessions, src.Budget.MaxCallsPerSecond),
		Source:             src.Type, Instance: src.Name,
		Retries:       src.Budget.RetryCount(),
		PostAllowlist: []string{SDKPath},
		Auth:          c.headers,
		Transport:     transport,
		Jar:           jar,
		RawBodyLimit:  MaxAnswer,
		// A SOAP fault (HTTP 500 with a Fault body) is an answer, not a
		// busy server: sending the same request again gives the same fault.
		Final:          func(code int, body []byte) bool { return bytes.Contains(body, []byte("Fault")) },
		ErrorBodyLimit: 8192,
		// A performance query of 100 VMs is built before a byte is sent.
		ResponseHeaderTimeout: 90 * time.Second,
		NoTimeoutRetry:        true,
	})
	c.http = h
	return c, err
}

// Stats are the client's calls and bytes so far.
func (c *Client) Stats() httpx.Stats { return c.http.Stats() }

// Budget is the source's shared call budget.
func (c *Client) Budget() *sched.Budget { return c.http.Budget() }

func (c *Client) headers(r *http.Request) {
	r.Header.Set("Content-Type", "text/xml; charset=utf-8")
	r.Header.Set("Accept", "text/xml, application/xml")
	c.mu.Lock()
	v := c.apiVer
	c.mu.Unlock()
	if v == "" {
		r.Header.Set("SOAPAction", "urn:vim25")
	} else {
		r.Header.Set("SOAPAction", "urn:vim25/"+v)
	}
}

const envHead = `<?xml version="1.0" encoding="UTF-8"?><soapenv:Envelope xmlns:soapenv="http://schemas.xmlsoap.org/soap/envelope/" xmlns:xsd="http://www.w3.org/2001/XMLSchema" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"><soapenv:Body>`
const envTail = `</soapenv:Body></soapenv:Envelope>`

// call sends one method with its inner body and decodes the answer's
// returnval into out (nil: ignored).
func (c *Client) call(ctx context.Context, op, inner string, out any) error {
	if !readOps[op] {
		return fmt.Errorf("vcenter %s: %w", op, httpx.ErrNotReadOnly)
	}
	body := envHead + "<" + op + ` xmlns="urn:vim25">` + inner + "</" + op + ">" + envTail
	var raw []byte
	err := c.http.PostXML(ctx, SDKPath, []byte(body), &raw)
	if err != nil {
		var se *httpx.StatusError
		if errors.As(err, &se) {
			if f := parseFault(op, []byte(se.Body)); f != nil {
				return f
			}
		}
		return err
	}
	if f := parseFault(op, raw); f != nil {
		return f
	}
	if out == nil {
		return nil
	}
	if err := decodeReturn(raw, out); err != nil {
		return fmt.Errorf("vCenter %s: answer not readable: %w", op, err)
	}
	return nil
}

// decodeReturn reads Envelope/Body/<op>Response into out, whose fields
// name the returnval children (or a slice of returnval).
func decodeReturn(raw []byte, out any) error {
	var env struct {
		Body struct {
			Resp struct {
				Inner []byte `xml:",innerxml"`
			} `xml:",any"`
		} `xml:"Body"`
	}
	if err := xml.Unmarshal(raw, &env); err != nil {
		return err
	}
	in := env.Body.Resp.Inner
	if len(bytes.TrimSpace(in)) == 0 && !bytes.Contains(raw, []byte("Response")) {
		if t := bytes.ToLower(raw[:min(len(raw), 512)]); bytes.Contains(t, []byte("<html")) || bytes.Contains(t, []byte("<!doctype html")) {
			return fmt.Errorf("%w (is the URL a vCenter?)", httpx.ErrHTMLAnswer)
		}
		return errors.New("no SOAP answer (is the URL a vCenter?)")
	}
	return xml.Unmarshal(append(append([]byte(`<r xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xmlns:xsd="http://www.w3.org/2001/XMLSchema">`), in...), "</r>"...), out)
}

// parseFault reads a SOAP fault, nil when the answer is none.
func parseFault(op string, raw []byte) *Fault {
	if !bytes.Contains(raw, []byte("Fault")) {
		return nil
	}
	var env struct {
		Body struct {
			Fault *struct {
				String string `xml:"faultstring"`
				Detail struct {
					Inner []struct {
						XMLName xml.Name
						Type    string `xml:"type,attr"`
					} `xml:",any"`
				} `xml:"detail"`
			} `xml:"Fault"`
		} `xml:"Body"`
	}
	if xml.Unmarshal(raw, &env) != nil || env.Body.Fault == nil {
		return nil
	}
	f := &Fault{Op: op, String: strings.TrimSpace(env.Body.Fault.String)}
	for _, d := range env.Body.Fault.Detail.Inner {
		k := d.Type
		if k == "" {
			k = d.XMLName.Local
		}
		if i := strings.LastIndex(k, ":"); i >= 0 {
			k = k[i+1:]
		}
		f.Kind = strings.TrimSuffix(k, "Fault")
		break
	}
	if f.Kind == "" { // some faults say it only in the text
		for _, k := range []string{"NotAuthenticated", "InvalidLogin", "ManagedObjectNotFound", "InvalidProperty", "NoPermission"} {
			if strings.Contains(f.String, k) {
				f.Kind = k
			}
		}
	}
	return f
}

// Content reads the service content (once per client; no login needed).
func (c *Client) Content(ctx context.Context) (*ServiceContent, error) {
	c.mu.Lock()
	sc := c.sc
	c.mu.Unlock()
	if sc != nil {
		return sc, nil
	}
	var r struct {
		SC ServiceContent `xml:"returnval"`
	}
	if err := c.call(ctx, "RetrieveServiceContent", `<_this type="ServiceInstance">ServiceInstance</_this>`, &r); err != nil {
		return nil, err
	}
	if r.SC.PropertyCollector.Value == "" || r.SC.RootFolder.Value == "" {
		return nil, errors.New("vCenter RetrieveServiceContent: no property collector in the answer (is the URL a vCenter or ESXi?)")
	}
	c.mu.Lock()
	c.sc = &r.SC
	c.apiVer = r.SC.About.APIVersion
	c.mu.Unlock()
	return &r.SC, nil
}

// login signs in once; later calls reuse the session cookie.
func (c *Client) login(ctx context.Context) error {
	sc, err := c.Content(ctx)
	if err != nil {
		return err
	}
	c.mu.Lock()
	if c.loggedIn {
		c.mu.Unlock()
		return nil
	}
	if time.Now().Before(c.loginStop) {
		err := c.loginErr
		c.mu.Unlock()
		return fmt.Errorf("%w (not tried again before %s, so the account is not locked)", err, c.loginStop.Format("15:04"))
	}
	c.mu.Unlock()
	pw, err := c.src.Password()
	if err != nil {
		return err
	}
	inner := sc.SessionManager.xml("_this") + "<userName>" + html.EscapeString(c.src.Username) + "</userName><password>" + html.EscapeString(pw) + "</password>"
	err = c.call(ctx, "Login", inner, nil)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		if IsFault(err, "InvalidLogin", "NoPermission") {
			c.loginStop, c.loginErr = time.Now().Add(LoginPause), err
		}
		return err
	}
	c.loggedIn, c.view = true, Ref{}
	c.logins++
	return nil
}

// Logins is how many times the client signed in.
func (c *Client) Logins() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.logins
}

// authed runs call after a login; when the session went away (vCenter
// restart, idle timeout) it signs in once more and repeats it.
func (c *Client) authed(ctx context.Context, call func() error) error {
	if err := c.login(ctx); err != nil {
		return err
	}
	err := call()
	if !IsFault(err, "NotAuthenticated") {
		return err
	}
	c.mu.Lock()
	c.loggedIn = false
	c.mu.Unlock()
	if err := c.login(ctx); err != nil {
		return err
	}
	return call()
}

// Logout ends the session (on stop). Errors are ignored.
func (c *Client) Logout(ctx context.Context) {
	c.mu.Lock()
	sc, in := c.sc, c.loggedIn
	c.loggedIn, c.view = false, Ref{}
	c.mu.Unlock()
	if sc == nil || !in {
		return
	}
	ctx, cancel := httpx.CleanupContext(ctx)
	defer cancel()
	_ = c.call(ctx, "Logout", sc.SessionManager.xml("_this"), nil)
}

// ViewTypes are the object types the session's container view lists.
var ViewTypes = []string{"HostSystem", "VirtualMachine", "Datastore", "ClusterComputeResource", "ComputeResource", "StoragePod"}

// containerView returns the session's view, made once per session.
func (c *Client) containerView(ctx context.Context) (Ref, error) {
	c.mu.Lock()
	v, sc := c.view, c.sc
	c.mu.Unlock()
	if v.Value != "" {
		return v, nil
	}
	var b strings.Builder
	b.WriteString(sc.ViewManager.xml("_this") + sc.RootFolder.xml("container"))
	for _, t := range ViewTypes {
		b.WriteString("<type>" + t + "</type>")
	}
	b.WriteString("<recursive>true</recursive>")
	var r struct {
		V Ref `xml:"returnval"`
	}
	if err := c.call(ctx, "CreateContainerView", b.String(), &r); err != nil {
		return Ref{}, err
	}
	c.mu.Lock()
	c.view = r.V
	c.mu.Unlock()
	return r.V, nil
}

// Prop is one property of an object, its value as XML.
type Prop struct {
	Name string `xml:"name"`
	Val  struct {
		Attrs []xml.Attr `xml:",any,attr"`
		Inner []byte     `xml:",innerxml"`
	} `xml:"val"`
}

// RefType is the type="" of a value that is an object reference
// (HostSystem, StoragePod, ...); "" when none.
func (p *Prop) RefType() string {
	for _, a := range p.Val.Attrs {
		if a.Name.Local == "type" && a.Name.Space == "" {
			return a.Value
		}
	}
	return ""
}

// RefOf is a reference-valued property, zero when not set.
func (o *Object) RefOf(name string) Ref {
	for i := range o.PropSet {
		if o.PropSet[i].Name == name {
			return Ref{Type: o.PropSet[i].RefType(), Value: strings.TrimSpace(string(o.PropSet[i].Val.Inner))}
		}
	}
	return Ref{}
}

// Object is one object and its asked properties.
type Object struct {
	Obj     Ref    `xml:"obj"`
	PropSet []Prop `xml:"propSet"`
	Missing []struct {
		Path  string `xml:"path"`
		Fault struct {
			Fault struct {
				Type string `xml:"type,attr"`
			} `xml:"fault"`
		} `xml:"fault"`
	} `xml:"missingSet"`
}

// Get returns the raw value of a property, nil when not set.
func (o *Object) Get(name string) []byte {
	for i := range o.PropSet {
		if o.PropSet[i].Name == name {
			return o.PropSet[i].Val.Inner
		}
	}
	return nil
}

// Str is a property as plain text.
func (o *Object) Str(name string) string {
	v := o.Get(name)
	if v == nil {
		return ""
	}
	return html.UnescapeString(strings.TrimSpace(string(v)))
}

type retrieveResult struct {
	R struct {
		Token   string   `xml:"token"`
		Objects []Object `xml:"objects"`
	} `xml:"returnval"`
}

// Retrieve reads the given properties of every object of a type in the
// session's view, page by page (each page handed to each). One call per page.
func (c *Client) Retrieve(ctx context.Context, typ string, paths []string, pageSize int, each func([]Object) error) error {
	return c.authed(ctx, func() error {
		err := c.retrieve(ctx, typ, paths, pageSize, each)
		if IsFault(err, "ManagedObjectNotFound") { // the view went away with an old session
			c.mu.Lock()
			c.view = Ref{}
			c.mu.Unlock()
			err = c.retrieve(ctx, typ, paths, pageSize, each)
		}
		return err
	})
}

func (c *Client) retrieve(ctx context.Context, typ string, paths []string, pageSize int, each func([]Object) error) error {
	view, err := c.containerView(ctx)
	if err != nil {
		return err
	}
	c.mu.Lock()
	sc := c.sc
	c.mu.Unlock()
	var b strings.Builder
	b.WriteString(sc.PropertyCollector.xml("_this"))
	b.WriteString("<specSet><propSet><type>" + typ + "</type><all>false</all>")
	for _, p := range paths {
		b.WriteString("<pathSet>" + html.EscapeString(p) + "</pathSet>")
	}
	b.WriteString("</propSet><objectSet>" + view.xml("obj") + `<skip>true</skip><selectSet xsi:type="TraversalSpec"><name>view</name><type>ContainerView</type><path>view</path><skip>false</skip></selectSet></objectSet></specSet>`)
	fmt.Fprintf(&b, "<options><maxObjects>%d</maxObjects></options>", max(pageSize, 1))
	var r retrieveResult
	if err := c.call(ctx, "RetrievePropertiesEx", b.String(), &r); err != nil {
		return err
	}
	for {
		if len(r.R.Objects) > 0 {
			if err := each(r.R.Objects); err != nil {
				return err
			}
		}
		if r.R.Token == "" {
			return nil
		}
		tok := r.R.Token
		r = retrieveResult{}
		if err := c.call(ctx, "ContinueRetrievePropertiesEx", sc.PropertyCollector.xml("_this")+"<token>"+html.EscapeString(tok)+"</token>", &r); err != nil {
			return err
		}
	}
}

// RetrieveOne reads properties of one object (the performance manager).
func (c *Client) RetrieveOne(ctx context.Context, obj Ref, paths []string) (*Object, error) {
	var out *Object
	err := c.authed(ctx, func() error {
		c.mu.Lock()
		sc := c.sc
		c.mu.Unlock()
		var b strings.Builder
		b.WriteString(sc.PropertyCollector.xml("_this"))
		b.WriteString("<specSet><propSet><type>" + obj.Type + "</type><all>false</all>")
		for _, p := range paths {
			b.WriteString("<pathSet>" + p + "</pathSet>")
		}
		b.WriteString("</propSet><objectSet>" + obj.xml("obj") + "<skip>false</skip></objectSet></specSet><options></options>")
		var r retrieveResult
		if err := c.call(ctx, "RetrievePropertiesEx", b.String(), &r); err != nil {
			return err
		}
		if len(r.R.Objects) == 0 {
			return fmt.Errorf("vCenter: %s %s has none of %v (permission?)", obj.Type, obj.Value, paths)
		}
		out = &r.R.Objects[0]
		return nil
	})
	return out, err
}
