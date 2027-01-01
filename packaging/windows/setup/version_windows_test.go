package main

import "testing"

func TestPreventDowngrade(t *testing.T) {
	for _, tc := range []struct {
		new, old string
		refuse   bool
	}{
		{"0.4.1", "0.3.0", false}, {"0.4.1", "0.4.1", false}, {"0.4.1", "0.10.0", true},
		{"0.4.1", "0.4.0-windows-dev", false}, {"0.4.1", "0.4.1.1", true}, {"0.4.1", "0.3.0-", true}, {"0.4.1", "0.3.0-unknown\n", true}, {"0.4.1-windows-dev", "0.4.1", true}, {"0.4.1", "broken", true}, {"0.4.1", "-1.4.0", true}, {"0.4.1", "", false}, {"garbage", "0.3.0", true},
	} {
		if older(tc.new, tc.old) != tc.refuse {
			t.Errorf("%q -> %q", tc.old, tc.new)
		}
	}
}
