//go:build windows

package windows

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"unsafe"

	win "golang.org/x/sys/windows"
)

// 비밀은 DPAPI로 잠가서 둔다. 이 PC의 이 계정(서비스에서는 시스템 계정)만 풀 수 있다. 파일을 들고 나가도 열리지 않는다.
// 그래서 PC를 새로 깔면 이 파일로는 되돌릴 수 없다. 그때를 위한 것이 복구 종이다.
const secretMark = "NOAH-DPAPI-1\n"

var secretName = regexp.MustCompile(`^[a-z][a-z0-9_.-]{1,80}$`)

func (w Windows) secret(name string) (string, error) {
	if !secretName.MatchString(name) || strings.Contains(name, "..") || strings.HasSuffix(name, ".") {
		return "", fmt.Errorf("비밀의 이름이 맞지 않습니다: %.40q", name)
	}
	return filepath.Join(w.Secrets, name), nil
}

func blob(b []byte) *win.DataBlob {
	if len(b) == 0 {
		return &win.DataBlob{}
	}
	return &win.DataBlob{Size: uint32(len(b)), Data: &b[0]}
}

func take(d *win.DataBlob) []byte {
	if d.Data == nil {
		return nil
	}
	in := unsafe.Slice(d.Data, d.Size)
	out := bytes.Clone(in)
	clear(in)
	_, _ = win.LocalFree(win.Handle(unsafe.Pointer(d.Data)))
	return out
}

func (w Windows) SaveSecret(name string, v []byte) error {
	p, err := w.secret(name)
	if err != nil {
		return err
	}
	if err := NewPrivateDir(w.Secrets); err != nil {
		return err
	}
	var out win.DataBlob
	what := []byte(secretMark + name) // 다른 이름의 비밀 파일로 바꿔치기하면 풀리지 않는다
	err = win.CryptProtectData(blob(v), nil, blob(what), 0, nil, win.CRYPTPROTECT_UI_FORBIDDEN, &out)
	runtime.KeepAlive(v)
	if err != nil {
		return fmt.Errorf("비밀을 잠그지 못했습니다: %w", err)
	}
	f, err := os.CreateTemp(w.Secrets, ".new-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(append([]byte(secretMark), take(&out)...)); err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), p)
}

func (w Windows) LoadSecret(name string) ([]byte, error) {
	p, err := w.secret(name)
	if err != nil {
		return nil, err
	}
	if err := checkOwned(p); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	b, ok := bytes.CutPrefix(b, []byte(secretMark))
	if !ok {
		return nil, fmt.Errorf("비밀 파일의 모양이 아닙니다: %s", name)
	}
	var out win.DataBlob
	what := []byte(secretMark + name)
	if err := win.CryptUnprotectData(blob(b), nil, blob(what), 0, nil, win.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, fmt.Errorf("이 PC의 이 계정으로는 비밀을 풀 수 없습니다: %w", err)
	}
	return take(&out), nil
}

func (w Windows) DeleteSecret(name string) error {
	p, err := w.secret(name)
	if err != nil {
		return err
	}
	if err := os.Remove(p); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
