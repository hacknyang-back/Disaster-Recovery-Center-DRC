//go:build linux && c7lab

// 전용 시험 initramfs의 PID 1. 디스크와 외부 네트워크가 없다.
// 시험용 루프백을 열고 직렬 통로에 HTTP 요청 한 건씩만 전달한다.
package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"fmt"
	"golang.org/x/sys/unix"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

func must(err error) {
	if err != nil {
		panic("C7 guest")
	}
}
func main() {
	if os.Getpid() != 1 {
		return
	}
	for _, p := range []string{"dev", "proc", "sys", "tmp"} {
		must(os.MkdirAll("/"+p, 0755))
	}
	must(unix.Mount("devtmpfs", "/dev", "devtmpfs", 0, ""))
	must(unix.Mount("proc", "/proc", "proc", 0, ""))
	must(unix.Mount("sysfs", "/sys", "sysfs", 0, ""))
	var console *os.File
	for i := 0; i < 200; i++ {
		console, _ = os.OpenFile("/dev/vport0p1", os.O_RDWR, 0)
		if console != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if console == nil {
		panic("virtio console missing")
	}
	sock, e := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM, 0)
	must(e)
	ifr, e := unix.NewIfreq("lo")
	must(e)
	ifr.SetUint16(unix.IFF_UP)
	must(unix.IoctlIfreq(sock, unix.SIOCSIFFLAGS, ifr))
	unix.Close(sock)
	listener, e := net.Listen("tcp4", "127.0.0.1:17865")
	must(e)
	read := bufio.NewReaderSize(console, 65536)
	receive := func() []byte {
		line, e := read.ReadString('\n')
		must(e)
		b, e := base64.StdEncoding.DecodeString(strings.TrimSpace(line))
		must(e)
		return b
	}
	fmt.Fprintln(console, "NOAHREADY")
	paper := receive()
	var serial sync.Mutex
	go http.Serve(listener, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serial.Lock()
		defer serial.Unlock()
		var b bytes.Buffer
		must(r.Write(&b))
		fmt.Fprintln(console, "Q"+base64.StdEncoding.EncodeToString(b.Bytes()))
		resp, e := http.ReadResponse(bufio.NewReader(bytes.NewReader(receive())), r)
		must(e)
		defer resp.Body.Close()
		for k, v := range resp.Header {
			w.Header()[k] = v
		}
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	}))
	if bytes.HasPrefix(paper, []byte("send:")) {
		must(unix.Mount("tmpfs", "/tmp", "tmpfs", 0, "size=384m"))
		os.Setenv("HOME", "/tmp")
		os.Setenv("TMPDIR", "/tmp")
		b, step := send(paper[5:])
		serial.Lock()
		if step != 0 {
			fmt.Fprintln(console, "FAIL", step)
		} else {
			fmt.Fprintln(console, "R"+base64.StdEncoding.EncodeToString(b))
		}
		for {
			unix.Pause()
		}
	}
	c := exec.Command("/receiver")
	c.Env = []string{"DRC_TEST_KOPIA=/kopia", "DRC_TEST_C7_PORT=17865", "HOME=/tmp", "TMPDIR=/tmp", "GOMAXPROCS=2", "PATH=/"}
	c.Stdin = bytes.NewReader(paper)
	b, e := c.Output()
	serial.Lock()
	if e != nil {
		fmt.Fprintln(console, "FAIL")
	} else {
		fmt.Fprintln(console, "R"+base64.StdEncoding.EncodeToString(b))
	}
	for {
		unix.Pause()
	}
}
