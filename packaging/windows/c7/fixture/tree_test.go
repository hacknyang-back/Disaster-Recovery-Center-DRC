package fixture

import "testing"

func TestC7PortableNames(t *testing.T) {
	seen := map[string]bool{}
	if !safe("장부/ABC.txt", seen) {
		t.Fatal("valid name")
	}
	for _, v := range []string{"장부/abc.TXT", "../new", "CON.txt", "AUX", "bad:stream", "space ", "folder\\file", "LPT2.txt"} {
		if safe(v, seen) {
			t.Fatal(v)
		}
	}
}
