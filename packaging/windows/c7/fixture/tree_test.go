package fixture

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestC7PortableNames(t *testing.T) {
	seen := map[string]bool{}
	if !safe(strings.Repeat("길", 85), seen) || safe(strings.Repeat("길", 104), seen) {
		t.Fatal("Linux UTF-8 component limit")
	}
	if !safe("장부/ABC.txt", seen) {
		t.Fatal("valid name")
	}
	for _, v := range []string{"장부/abc.TXT", "../new", "CON.txt", "AUX", "bad:stream", "space ", "folder\\file", "LPT2.txt", "CONIN$.txt", "conout$", "test/COM¹.txt", "Lpt²", "com³", "aux .log", "file\x1c.txt"} {
		if safe(v, seen) {
			t.Fatal(v)
		}
	}
}

func TestC7RequireDirectory(t *testing.T) {
	p := filepath.Join(t.TempDir(), "single")
	if err := os.WriteFile(p, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Tree(p); err == nil {
		t.Fatal("file passed as empty tree")
	}
}
