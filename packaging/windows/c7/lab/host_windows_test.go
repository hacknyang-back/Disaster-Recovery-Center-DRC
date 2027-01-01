//go:build windows && c7lab

package main

import (
	"net/http"
	"testing"
)

func TestLabTransport(t *testing.T) {
	const root = "http://127.0.0.1:17865/noah-test"
	for _, v := range []struct {
		method, path string
		send, ok     bool
	}{
		{"GET", "?list-type=2", false, true}, {"HEAD", "/noah/test/x", false, true},
		{"PUT", "/noah/test/x", false, false}, {"PUT", "/noah/test/x", true, true},
		{"PUT", "/noah/test/x?acl", true, false}, {"DELETE", "/noah/test/x", true, false},
		{"GET", "-other", false, false}, {"PUT", "/noah/other/x", true, false},
		{"GET", "/noah/test/%2e%2e/other", true, false},
	} {
		r, e := http.NewRequest(v.method, root+v.path, nil)
		if e != nil {
			t.Fatal(e)
		}
		r.URL.Scheme, r.URL.Host = "", ""
		if allowed(r, v.send) != v.ok {
			t.Errorf("unexpected access: %+v", v)
		}
		r.Host = "example.invalid"
		if allowed(r, v.send) {
			t.Error("wrong host accepted")
		}
	}
}
