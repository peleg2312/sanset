package ucs

import "testing"

// sessionExpired must read every way UCS says "this cookie is gone": code
// 552 and 555 (ucsmsdk/ucscsession: 555 on aaaLogout means already gone),
// words, and the ERR-session-not-found form; never a login that failed.
func TestSessionExpiredForms(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"552", &APIError{Method: "configResolveClass", Code: "552", Descr: "Authorization required"}, true},
		{"555 logout", &APIError{Method: "aaaLogout", Code: "555", Descr: "Session not found"}, true},
		{"555 no words", &APIError{Method: "configResolveClass", Code: "555", Descr: ""}, true},
		{"fsm form", &APIError{Method: "configResolveClass", Code: "", Descr: "ERR-session-not-found"}, true},
		{"fsm authz", &APIError{Method: "configResolveClass", Code: "", Descr: "ERR-authorization-required"}, true},
		{"max sessions", &APIError{Method: "configResolveClass", Code: "552", Descr: "ERR-max-userid-sessions-reached"}, false},
		{"login 555", &APIError{Method: "aaaLogin", Code: "555", Descr: "x"}, false},
		{"other", &APIError{Method: "configResolveClass", Code: "103", Descr: "unknown class"}, false},
	} {
		if got := sessionExpired(tc.err); got != tc.want {
			t.Errorf("%s: sessionExpired = %v, want %v", tc.name, got, tc.want)
		}
	}
}
