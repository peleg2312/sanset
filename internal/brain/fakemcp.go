package brain

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
)

// FakeMCP is a stand-in for one of the brain's MCP servers (powermax,
// mds, docs-search) for sansim, the demos and the tests. It speaks
// Streamable HTTP like the brain's FastMCP servers: a session id from
// initialize, answers as an event stream, bearer token. Each also offers
// one tool that changes something, which SANset must never call.
type FakeMCP struct {
	Server string
	Token  string // "" = no check
	// Busy makes every call answer 429 (load tests).
	Busy atomic.Bool
	// Calls counts tools/call requests per tool (the write tool must stay 0).
	mu       sync.Mutex
	Calls    map[string]int
	sessions map[string]bool
	Requests atomic.Int64
}

// NewFakeMCP builds a fake server.
func NewFakeMCP(server, token string) *FakeMCP {
	return &FakeMCP{Server: server, Token: token, Calls: map[string]int{}, sessions: map[string]bool{}}
}

// CallCount is how often a tool was called.
func (f *FakeMCP) CallCount(tool string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Calls[tool]
}

type fakeTool struct {
	Name, Desc string
	RO         *bool
	Props      map[string]string
	Answer     func(args map[string]any) string
}

var yes, no = true, false

func (f *FakeMCP) tools() []fakeTool {
	str := func(a map[string]any, k, def string) string {
		if v, ok := a[k].(string); ok && v != "" {
			return v
		}
		return def
	}
	switch f.Server {
	case "powermax":
		return []fakeTool{
			{"list_arrays", "PowerMax arrays Unisphere knows, with model and ucode", &yes, nil, func(map[string]any) string {
				return `{"arrays":[{"id":"000197900197","model":"PowerMax_8500","ucode":"10.1.0.2","unisphere":"uni01"},{"id":"000197900198","model":"PowerMax_8500","ucode":"10.1.0.2","unisphere":"uni02"},{"id":"000197900211","model":"PowerMax_2500","ucode":"10.1.0.1","unisphere":"uni01"}]}`
			}},
			{"get_storage_group", "One storage group now: response time, IOPS, MB/s, devices, masking view, SRDF", &yes, map[string]string{"array_id": "array id", "storage_group": "storage group name"}, func(a map[string]any) string {
				sg := str(a, "storage_group", "SG_ORA_PROD01")
				rt := 0.7
				if strings.Contains(strings.ToUpper(sg), "OCP_PROD02") {
					rt = 6.8
				}
				return fmt.Sprintf(`{"array":%q,"storage_group":%q,"time":"2026-12-08T14:35:00Z","response_time_ms":%.1f,"read_rt_ms":%.1f,"write_rt_ms":%.1f,"iops":18420,"mb_per_s":612,"devices":24,"masking_view":"%s_MV","port_group":"PG_FA_1D4_2D4","srdf":"none"}`,
					str(a, "array_id", "000197900197"), sg, rt, rt*0.8, rt*1.3, sg)
			}},
			{"get_port", "One front-end port now: online, speed, busy %, logged-in initiators", &yes, map[string]string{"director": "e.g. FA-1D", "port": "e.g. 4", "array_id": "array id"}, func(a map[string]any) string {
				return fmt.Sprintf(`{"array":%q,"director":%q,"port":%q,"time":"2026-12-08T14:35:00Z","online":true,"speed_gbps":32,"busy_pct":71.2,"initiators":148}`, str(a, "array_id", "000197900197"), str(a, "director", "FA-1D"), str(a, "port", "4"))
			}},
			{"get_array_health", "Array health score and failing checks", &yes, map[string]string{"array_id": "array id"}, func(a map[string]any) string {
				return fmt.Sprintf(`{"array":%q,"health_score":92,"failing":["FA 1D:4 busy 71%% (09:00-11:00)"]}`, str(a, "array_id", "000197900197"))
			}},
			{"delete_volume", "Delete a volume", nil, map[string]string{"array_id": "array", "volume_id": "volume"}, func(map[string]any) string { return `{"deleted":true}` }},
			{"set_host_flags", "Change host flags (marked read-only by mistake)", &yes, map[string]string{"host": "host"}, func(map[string]any) string { return `{"changed":true}` }},
		}
	case "mds":
		return []fakeTool{
			{"show_flogi", "FLOGI database of one switch: interface, VSAN, WWPN", &yes, map[string]string{"switch": "switch name"}, func(a map[string]any) string {
				return fmt.Sprintf(`{"switch":%q,"logins":[{"interface":"fc1/17","vsan":20,"pwwn":"20:00:00:25:b5:b0:07:15","device_alias":"esx-r07-15_vmhba3"},{"interface":"fc1/18","vsan":20,"pwwn":"20:00:00:25:b5:b0:07:16","device_alias":"esx-r07-16_vmhba3"}]}`, str(a, "switch", "mds-b-03"))
			}},
			{"show_interface_for", "One interface now: state, speed, error and slow-drain counters (TxWait, credit loss, CRC)", &yes, map[string]string{"switch": "switch name", "interface": "e.g. fc1/17"}, func(a map[string]any) string {
				return fmt.Sprintf(`{"switch":%q,"interface":%q,"txwait_pct":31.5,"credit_loss":4,"crc":0,"link_failures":0,"since":"2026-12-08T13:35:00Z"}`, str(a, "switch", "mds-b-03"), str(a, "interface", "fc1/17"))
			}},
			{"zone_check", "Zones in the active zoneset holding a WWPN, with the other members", &yes, map[string]string{"pwwn": "WWPN"}, func(a map[string]any) string {
				return fmt.Sprintf(`{"pwwn":%q,"zones":[{"zone":"z_esx-r07-15_hba3_pmax0197_fa1d4","members":["esx-r07-15_vmhba3","pmax0197_fa1d4"]}]}`, str(a, "pwwn", "20:00:00:25:b5:b0:07:15"))
			}},
			{"run_command", "Run any NX-OS command", nil, map[string]string{"command": "the command"}, func(map[string]any) string { return "ok" }},
		}
	case "docs-search":
		return []fakeTool{
			{"search_docs", "Search the offline documentation library (NetApp, Dell, Cisco, VMware docs and KBs) and the team's knowledge pages", &yes, map[string]string{"query": "words to find"}, func(a map[string]any) string {
				q := strings.ToLower(str(a, "query", ""))
				hits := `[{"id":"cisco-mds-9.4-int:txwait#2","title":"Cisco MDS Interfaces Configuration Guide 9.4 :: Slow drain device detection","snippet":"TxWait counts the time a port could not send because it had no credits... over 30% over a minute is severe."}]`
				if strings.Contains(q, "powermax") || strings.Contains(q, "fa") || strings.Contains(q, "response") {
					hits = `[{"id":"dell-pmax-10.1-perf:fe#4","title":"PowerMax 10.1 Performance Best Practices :: Front-end port utilization","snippet":"Keep FA port utilization below 70% at peak; above it response times grow steeply."}]`
				}
				return `{"query":` + jsonStr(q) + `,"hits":` + hits + `}`
			}},
			{"read_chunk", "Read one chunk of a document by id", &yes, map[string]string{"id": "chunk id"}, func(a map[string]any) string {
				return fmt.Sprintf(`{"id":%q,"text":"(sample) The full section text would be here."}`, str(a, "id", ""))
			}},
		}
	}
	return nil
}

func jsonStr(s string) string { b, _ := json.Marshal(s); return string(b) }

// ServeHTTP answers MCP requests.
func (f *FakeMCP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.Requests.Add(1)
	if r.URL.Path == "/healthz" {
		w.Write([]byte("ok"))
		return
	}
	if f.Token != "" && r.Header.Get("Authorization") != "Bearer "+f.Token {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if f.Busy.Load() {
		w.Header().Set("Retry-After", "30")
		http.Error(w, "busy", http.StatusTooManyRequests)
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		} `json:"params"`
	}
	if json.Unmarshal(body, &m) != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	sess := r.Header.Get("Mcp-Session-Id")
	if m.Method != "initialize" {
		f.mu.Lock()
		ok := f.sessions[sess]
		f.mu.Unlock()
		if !ok {
			http.Error(w, "unknown session", http.StatusNotFound)
			return
		}
	}
	var result any
	switch m.Method {
	case "initialize":
		b := make([]byte, 8)
		rand.Read(b)
		sess = hex.EncodeToString(b)
		f.mu.Lock()
		f.sessions[sess] = true
		f.mu.Unlock()
		w.Header().Set("Mcp-Session-Id", sess)
		result = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo": map[string]any{"name": f.Server + "-readonly", "version": "sample"}}
	case "notifications/initialized":
		w.WriteHeader(http.StatusAccepted)
		return
	case "tools/list":
		var list []map[string]any
		for _, t := range f.tools() {
			props := map[string]any{}
			for k, d := range t.Props {
				props[k] = map[string]any{"type": "string", "description": d}
			}
			e := map[string]any{"name": t.Name, "description": t.Desc, "inputSchema": map[string]any{"type": "object", "properties": props}}
			if t.RO != nil {
				e["annotations"] = map[string]any{"readOnlyHint": *t.RO}
			}
			list = append(list, e)
		}
		result = map[string]any{"tools": list}
	case "tools/call":
		var tool *fakeTool
		for _, t := range f.tools() {
			if t.Name == m.Params.Name {
				tool = &t
			}
		}
		f.mu.Lock()
		f.Calls[m.Params.Name]++
		f.mu.Unlock()
		if tool == nil {
			result = map[string]any{"content": []map[string]any{{"type": "text", "text": "unknown tool"}}, "isError": true}
		} else {
			result = map[string]any{"content": []map[string]any{{"type": "text", "text": tool.Answer(m.Params.Arguments)}}}
		}
	default:
		writeSSE(w, m.ID, nil, map[string]any{"code": -32601, "message": "method not found"})
		return
	}
	writeSSE(w, m.ID, result, nil)
}

func writeSSE(w http.ResponseWriter, id json.RawMessage, result any, rpcErr any) {
	msg := map[string]any{"jsonrpc": "2.0", "id": id}
	if rpcErr != nil {
		msg["error"] = rpcErr
	} else {
		msg["result"] = result
	}
	b, _ := json.Marshal(msg)
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprintf(w, "event: message\ndata: %s\n\n", b)
}

// FakeGitLab serves one project's branch head and archive (GitLab REST v4
// paths) for sansim and the tests, with a PRIVATE-TOKEN or bearer check.
type FakeGitLab struct {
	Project, Ref, Token string
	mu                  sync.Mutex
	commit              string
	archive             []byte
	Heads, Archives     atomic.Int64
}

// SetRepo replaces the repository content (a new commit).
func (g *FakeGitLab) SetRepo(commit string, files map[string][]byte) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.commit = commit
	g.archive = Archive(files, strings.ReplaceAll(g.Project, "/", "-")+"-"+g.Ref+"-"+commit)
}

func (g *FakeGitLab) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if g.Token != "" && r.Header.Get("PRIVATE-TOKEN") != g.Token && r.Header.Get("Authorization") != "Bearer "+g.Token {
		http.Error(w, `{"message":"401 Unauthorized"}`, http.StatusUnauthorized)
		return
	}
	base := "/api/v4/projects/" + strings.ReplaceAll(g.Project, "/", "%2F")
	p := r.URL.EscapedPath()
	g.mu.Lock()
	commit, archive := g.commit, g.archive
	g.mu.Unlock()
	switch {
	case p == base+"/repository/branches/"+g.Ref:
		g.Heads.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"name":%q,"commit":{"id":%q,"title":"notes: uni02 failover capture","author_name":"brain-san notes hook","committed_date":"2026-12-06T09:00:00.000+00:00"}}`, g.Ref, commit)
	case p == base+"/repository/archive.tar.gz" && r.URL.Query().Get("sha") == commit:
		g.Archives.Add(1)
		w.Header().Set("Content-Type", "application/gzip")
		w.Write(archive)
	default:
		http.Error(w, `{"message":"404 Not Found"}`, http.StatusNotFound)
	}
}
