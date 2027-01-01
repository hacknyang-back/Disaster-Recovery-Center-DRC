package app

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/windows"
)

// 상태 폴더의 잠금을 얻은 뒤에만 호출한다. 이름표는 백업할 설정과 별도로
// 보관한다. 이전 버전의 표시 없는 폴더나 비슷한 이름만 가진 자료는 남긴다.
func (a *App) prepareTemp() error {
	p := a.path(".noah-temp-id")
	st, err := os.Lstat(p)
	switch {
	case errors.Is(err, os.ErrNotExist):
		a.tempTag = rand.Text()
		if err := writeFile(p, []byte(a.tempTag)); err != nil {
			return err
		}
	case err != nil:
		return err
	case !st.Mode().IsRegular() || st.Size() < 26 || st.Size() > 128:
		return errors.New("임시 폴더의 이름표를 확인할 수 없습니다")
	default:
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if strings.Trim(string(b), "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") != "" {
			return errors.New("임시 폴더의 이름표가 손상되었습니다")
		}
		a.tempTag = string(b)
	}
	a.tempTag += "-"
	for _, d := range []string{"tmp", "work"} {
		root := a.path(d)
		if err := os.MkdirAll(root, 0700); err != nil {
			return err
		}
		if err := windows.Plain(root); err != nil {
			return err
		}
		list, err := os.ReadDir(root)
		if err != nil {
			return err
		}
		for _, entry := range list {
			if !entry.IsDir() || !a.ownsTemp(d, entry.Name()) {
				continue
			}
			child := filepath.Join(root, entry.Name())
			if err := windows.Plain(child); err != nil {
				return err
			}
			if err := removeAll(child); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *App) ownsTemp(root, name string) bool {
	kind, rest, ok := strings.Cut(name, "-")
	if !ok || a.tempTag == "" {
		return false
	}
	switch kind {
	case "remote", "records", "engine", "truth":
		if root != "tmp" {
			return false
		}
	case "room", "copy":
		if root != "work" {
			return false
		}
	default:
		return false
	}
	n, ok := strings.CutPrefix(rest, a.tempTag)
	return ok && len(n) > 0 && len(n) <= 10 && strings.Trim(n, "0123456789") == ""
}
