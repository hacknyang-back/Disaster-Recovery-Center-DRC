// noah-open 은 시작 메뉴의 "노아"다. 통로로 서비스에게 한 번만 쓰는 표를 받아 브라우저로 화면을 연다.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	win "golang.org/x/sys/windows"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/windows"
)

func main() {
	_ = win.SetDefaultDllDirectories(win.LOAD_LIBRARY_SEARCH_SYSTEM32)
	u, err := ticket()
	if err == nil {
		if len(os.Args) == 2 && os.Args[1] == "--check" { // 브라우저를 켜지 않고 들어갈 수 있는지만 본다
			return
		}
		verb, _ := win.UTF16PtrFromString("open")
		var p *uint16
		if p, err = win.UTF16PtrFromString(u); err == nil {
			err = win.ShellExecute(0, verb, p, nil, nil, win.SW_SHOWNORMAL)
		}
	}
	if err == nil {
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "--check" {
		_, _ = os.Stderr.WriteString(err.Error() + "\n")
		os.Exit(1)
	}
	t, _ := win.UTF16PtrFromString("노아를 열지 못했습니다.\n\n" + err.Error())
	c, _ := win.UTF16PtrFromString("노아")
	_, _ = win.MessageBox(0, t, c, win.MB_ICONERROR|win.MB_SETFOREGROUND)
	os.Exit(1)
}

func ticket() (string, error) {
	data, err := win.KnownFolderPath(win.FOLDERID_ProgramData, win.KF_FLAG_DONT_VERIFY)
	if err != nil {
		return "", err
	}
	state := filepath.Join(data, "Noah")
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	c := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return windows.Windows{}.DialLocal(ctx, state)
	}}}
	for {
		q, err := http.NewRequestWithContext(ctx, "POST", "http://drc/api/own/ticket", bytes.NewReader(nil))
		if err != nil {
			return "", err
		}
		r, err := c.Do(q)
		if errors.Is(err, win.ERROR_FILE_NOT_FOUND) && ctx.Err() == nil { // PC를 막 켰으면 서비스가 아직 켜지는 중이다
			select {
			case <-ctx.Done():
			case <-time.After(300 * time.Millisecond):
				continue
			}
		}
		switch {
		case errors.Is(err, win.ERROR_ACCESS_DENIED):
			return "", errors.New("이 계정은 노아를 쓸 수 없습니다. 노아를 설치한 사람으로 로그인하세요.")
		case ctx.Err() != nil || errors.Is(err, win.ERROR_FILE_NOT_FOUND):
			return "", errors.New("노아 서비스가 꺼져 있습니다. PC를 다시 켜 보세요. 그래도 안 되면 설치 파일을 다시 실행하세요.")
		case err != nil:
			return "", err
		}
		var got struct{ URL, Error string }
		err = json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&got)
		_ = r.Body.Close()
		if err != nil {
			return "", err
		}
		if u, err := url.Parse(got.URL); r.StatusCode != 200 || err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" {
			return "", errors.New("노아가 화면의 주소를 주지 않았습니다. " + got.Error)
		}
		return got.URL, nil
	}
}
