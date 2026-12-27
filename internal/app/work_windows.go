package app

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	win "golang.org/x/sys/windows"
)

// ServiceName 은 Windows 서비스의 이름이다.
const ServiceName = "Noah"

// installed 는 이 프로그램이 Program Files에 설치된 것인지다. 그 폴더는 관리자만 쓸 수 있다.
func installed(self string) bool {
	for _, id := range []*win.KNOWNFOLDERID{win.FOLDERID_ProgramFiles, win.FOLDERID_ProgramFilesX64} {
		if d, err := win.KnownFolderPath(id, win.KF_FLAG_DONT_VERIFY); err == nil && d != "" && strings.HasPrefix(strings.ToLower(self), strings.ToLower(d)+`\`) {
			return true
		}
	}
	return false
}

// Here 는 엔진과 상태 폴더의 자리를 정하고, 설치된 노아인지 답한다. 무엇보다 먼저 부른다.
func Here() (sys bool) {
	_ = win.SetDefaultDllDirectories(win.LOAD_LIBRARY_SEARCH_SYSTEM32) // 옆에 놓인 가짜 DLL을 부르지 않는다
	self, err := os.Executable()
	if err != nil {
		return false
	}
	sys = installed(self)
	set := func(k, v string) {
		if sys || os.Getenv(k) == "" { // 설치한 노아는 환경 변수를 믿지 않는다. 보통 권한의 프로그램이 바꿔 두면, 관리자 창에서 친 명령이 가짜 엔진을 켜게 된다
			_ = os.Setenv(k, v)
		}
	}
	set("DRC_ENGINE", filepath.Join(filepath.Dir(self), "engine", "kopia.exe"))
	id := win.FOLDERID_LocalAppData
	if sys {
		id = win.FOLDERID_ProgramData
	}
	if d, err := win.KnownFolderPath(id, win.KF_FLAG_DONT_VERIFY); err == nil {
		set("DRC_HOME", filepath.Join(d, "Noah"))
	}
	return sys
}

// WorkWindows 는 일꾼이다. 서비스에서도, 설치하지 않고 켠 창에서도 이것이 돈다.
func WorkWindows(ctx context.Context, schedule, screen bool, ready func()) error {
	a, err := openWindows(Options{})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() { a.RunWindows(ctx, schedule); close(done) }()
	ready()
	err = a.ServeWindows(ctx, screen)
	cancel()
	<-done
	_ = a.Close()
	if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}
