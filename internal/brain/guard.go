package brain

import (
	"fmt"
	"regexp"
	"strings"
)

// SANset's read-only guard for the brain's MCP tools. The brain enforces
// the same rule with its PreToolUse hook (block-write-tools.py); SANset
// runs no hook from the brain, so it applies the rule itself, twice: a tool
// is only offered when it reads, and every call's arguments are checked
// again before it is sent.

// The word lists follow the brain's hook.
var readFirst = set("get", "list", "show", "describe", "search", "query", "read", "find", "lookup", "fetch",
	"count", "explain", "resolve", "trace", "check", "audit", "report", "summarize", "summary",
	"inventory", "health", "status", "stats", "metrics", "performance", "investigate", "scan",
	"validate", "diff", "compare", "what", "test", "ping", "ls", "cat", "display", "view")

var writeWords = set("create", "delete", "destroy", "remove", "rm", "update", "modify", "set", "patch", "put", "apply", "quiesce", "resync",
	"add", "provision", "unmap", "resize", "expand", "shrink", "rename", "move", "migrate", "restore",
	"revert", "rollback", "clone", "enable", "disable", "reboot", "restart", "shutdown", "poweron",
	"poweroff", "power", "attach", "detach", "mount", "unmount", "write", "edit", "assign",
	"unassign", "associate", "disassociate", "commit", "deploy", "install", "upgrade", "reset",
	"clear", "kill", "terminate", "start", "stop", "suspend", "resume", "failover", "failback",
	"establish", "split", "swap", "unlink", "offline", "online", "purge", "format", "wipe", "acknowledge",
	"ack", "cancel", "sync", "flush", "resubmit", "recover", "setup",
	// tools that run whatever they are given
	"invoke", "execute", "exec", "run", "action", "trigger", "perform", "send", "post", "takeover", "giveback",
	"abort", "release", "script", "raw", "passthrough", "schedule", "backup", "rerun",
	// SANset adds: reloading a config changes what a server does (Harvest MCP reload_prometheus_rules)
	"reload")

var cliKeys = set("command", "cmd", "cli", "cli_command", "commands", "cmd_line", "command_line", "operation")
var cliRead = set("show", "get", "list", "display", "dir", "ls", "cat", "describe", "terminal")
var methodKeys = set("method", "http_method", "verb", "request_method", "http_verb", "action")
var sqlKeys = set("sql", "query", "statement")
var sqlWrite = regexp.MustCompile(`(?i)\b(insert\s+(or\s+\w+\s+)?into|replace\s+into|update\s+\S+\s+set|delete\s+from|drop\s|alter\s|create\s|truncate\s|grant\s|revoke\s|merge\s+into|copy\s)`)

func set(v ...string) map[string]bool {
	m := make(map[string]bool, len(v))
	for _, x := range v {
		m[x] = true
	}
	return m
}

var reCamel = regexp.MustCompile(`([a-z0-9])([A-Z])`)
var reSplit = regexp.MustCompile(`[^a-z0-9]+`)

// nameTokens splits get_storageGroup-list into [get storage group list].
func nameTokens(name string) []string {
	name = strings.ToLower(reCamel.ReplaceAllString(name, "${1}_${2}"))
	var out []string
	for _, t := range reSplit.Split(name, -1) {
		if t != "" {
			out = append(out, t)
		}
	}
	return out
}

// ToolAnnotations are the MCP hints a server gives about a tool.
type ToolAnnotations struct {
	ReadOnlyHint    *bool  `json:"readOnlyHint,omitempty"`
	DestructiveHint *bool  `json:"destructiveHint,omitempty"`
	OpenWorldHint   *bool  `json:"openWorldHint,omitempty"`
	Title           string `json:"title,omitempty"`
}

// WhyNotReadOnly says why a tool is not offered ("" = it reads). A tool
// must not look like a change by its name, must not say it is
// destructive, and must either say it is read only or start with a read
// verb (servers that give no hints, like some vendors').
func WhyNotReadOnly(name string, a ToolAnnotations) string {
	toks := nameTokens(name)
	bad := []string{}
	if len(toks) > 0 && readFirst[toks[0]] {
		// get_snapshot_restores reads; get_and_delete does not
		for i, t := range toks {
			if writeWords[t] && i > 0 && (i == len(toks)-1 || toks[i-1] == "and" || toks[i-1] == "then" || toks[i-1] == "or") {
				bad = append(bad, t)
			}
		}
	} else {
		for _, t := range toks {
			if writeWords[t] {
				bad = append(bad, t)
			}
		}
	}
	switch {
	case len(bad) > 0:
		return "its name looks like a change (" + strings.Join(bad, ", ") + ")"
	case a.DestructiveHint != nil && *a.DestructiveHint && (a.ReadOnlyHint == nil || !*a.ReadOnlyHint):
		return "the server marks it destructive"
	case a.ReadOnlyHint != nil && *a.ReadOnlyHint:
		return ""
	case a.ReadOnlyHint != nil && !*a.ReadOnlyHint:
		return "the server says it is not read only"
	case len(toks) > 0 && readFirst[toks[0]]:
		return ""
	}
	return "the server does not mark it read only and its name does not start with a read verb"
}

// WhyRefuseCall checks one call's arguments ("" = send it): an HTTP method
// that writes, SQL that changes data, a CLI command that is not a show.
func WhyRefuseCall(args map[string]any) string {
	for k, v := range args {
		lk := strings.ToLower(k)
		if methodKeys[lk] {
			if m := strings.ToUpper(strings.TrimSpace(fmt.Sprint(v))); m == "POST" || m == "PUT" || m == "PATCH" || m == "DELETE" {
				return "HTTP " + m + " request"
			}
		}
		if sqlKeys[lk] {
			if s, ok := v.(string); ok && sqlWrite.MatchString(s) {
				return "SQL statement that changes data"
			}
		}
		if cliKeys[lk] {
			cmds := []any{v}
			if l, ok := v.([]any); ok {
				cmds = l
			}
			for _, c := range cmds {
				for _, st := range regexp.MustCompile(`[;\n|]`).Split(fmt.Sprint(c), -1) {
					f := strings.Fields(strings.ToLower(st))
					if len(f) > 0 && !cliRead[f[0]] {
						return fmt.Sprintf("CLI command does not start with show/get/list: %q", strings.TrimSpace(st))
					}
				}
			}
		}
		if why := refuseNested(v); why != "" {
			return why
		}
	}
	return ""
}

// refuseNested checks objects inside a call's arguments, also inside
// lists ({"requests": [{"method": "DELETE"}]}).
func refuseNested(v any) string {
	switch x := v.(type) {
	case map[string]any:
		return WhyRefuseCall(x)
	case []any:
		for _, e := range x {
			if why := refuseNested(e); why != "" {
				return why
			}
		}
	}
	return ""
}

// Denied says whether a deny pattern (with *) matches the tool name.
func Denied(name string, deny []string) bool {
	for _, d := range deny {
		re := "^" + strings.ReplaceAll(regexp.QuoteMeta(strings.TrimSpace(d)), `\*`, ".*") + "$"
		if ok, _ := regexp.MatchString(re, name); ok {
			return true
		}
	}
	return false
}
