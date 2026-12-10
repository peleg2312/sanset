package httpx

import "testing"

func TestBodyMessageForms(t *testing.T) {
	for _, c := range []struct{ body, want string }{
		{`{"message":"Cannot find role","httpStatusCode":403,"errorCode":1}`, "Cannot find role"},
		{`{"message":["a","b"]}`, "a; b"},
		{`{"message":{"description":"no perf role on 000197900049"}}`, "no perf role on 000197900049"},
		{`{"message":null,"error":"denied"}`, "denied"},
		{`{"errors":[{"message":"bad id"}]}`, "bad id"},
		{`{"httpStatusCode":500}`, ""},
	} {
		if got := bodyMessage(c.body); got != c.want {
			t.Errorf("%s: got %q, want %q", c.body, got, c.want)
		}
	}
}
