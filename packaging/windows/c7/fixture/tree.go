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
	Name                string
	Dir                 bool
	Size, Modified      int64
	ReadOnly            bool
	Mode                uint32
	StreamsKnown, Extra bool
	Hash                [32]byte
}

func safe(name string, seen map[string]bool) bool {
	if !fs.ValidPath(name) || strings.IndexFunc(name, func(r rune) bool { return r < 32 }) >= 0 || strings.ContainsAny(name, "\\:*?\"<>|") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if len(part) > 255 || strings.TrimRight(part, ". ") != part {
			return false
		}
		stem, _, _ := strings.Cut(strings.ToUpper(part), ".")
		stem = strings.TrimRight(stem, " ")
		switch stem {
		case "CON", "AUX", "PRN", "NUL", "CONIN$", "CONOUT$":
			return false
		}
		if strings.HasPrefix(stem, "LPT") || strings.HasPrefix(stem, "COM") {
			switch stem[3:] {
			case "1", "2", "3", "4", "5", "6", "7", "8", "9", "¹", "²", "³":
				return false
			}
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
	base, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer base.Close()
	var out []Entry
	seen := map[string]bool{}
	err = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && p == root && !d.IsDir() {
			return errors.New("시험 루트가 실제 폴더가 아닙니다")
		}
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
		f, err := base.Open(n)
		if err != nil {
			return err
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return err
		}
		e := Entry{Name: name, Dir: d.IsDir(), Modified: st.ModTime().UnixNano(), ReadOnly: st.Mode().Perm()&0200 == 0}
		e.Mode = uint32(st.Mode().Perm())
		if err := streams(base, n, &e); err != nil {
			return err
		}
		if !e.Dir {
			h := sha256.New()
			e.Size, err = io.Copy(h, f)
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
