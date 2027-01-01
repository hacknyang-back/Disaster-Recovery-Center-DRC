// Package fixture는 격리된 C7 시험 두 끝에서 각자 계산하는 목록이다.
package fixture

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

type Entry struct {
	Name           string
	Dir            bool
	Size, Modified int64
	ReadOnly       bool
	Hash           [32]byte
}

func safe(name string, seen map[string]bool) bool {
	if !fs.ValidPath(name) || strings.ContainsAny(name, "\\:*?\"<>|") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if strings.TrimRight(part, ". ") != part {
			return false
		}
		stem, _, _ := strings.Cut(strings.ToUpper(part), ".")
		switch stem {
		case "CON", "AUX", "PRN", "NUL":
			return false
		}
		if len(stem) == 4 && (strings.HasPrefix(stem, "LPT") || strings.HasPrefix(stem, "COM")) && stem[3] >= '1' && stem[3] <= '9' {
			return false
		}
	}
	key := strings.ToUpper(name)
	if seen[key] {
		return false
	}
	seen[key] = true
	return true
}
func Tree(root string) ([]Entry, error) {
	var out []Entry
	seen := map[string]bool{}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || p == root {
			return err
		}
		n, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(n)
		if !safe(name, seen) || (!d.IsDir() && !d.Type().IsRegular()) {
			return errors.New("호환되지 않는 이름 또는 종류")
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		e := Entry{Name: name, Dir: d.IsDir(), Modified: st.ModTime().UnixNano(), ReadOnly: st.Mode().Perm()&0200 == 0}
		if !e.Dir {
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			h := sha256.New()
			e.Size, err = io.Copy(h, f)
			f.Close()
			if err != nil || e.Size != st.Size() {
				return fmt.Errorf("불완전한 시험 파일")
			}
			copy(e.Hash[:], h.Sum(nil))
		}
		out = append(out, e)
		return nil
	})
	return out, err
}
