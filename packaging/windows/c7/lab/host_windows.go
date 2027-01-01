//go:build windows && c7lab

// Windows C7 시험 전용. 복구 종이는 PID를 확인한 로컬 직렬 통로로만 보낸다.
// 게스트에서 지정한 서버로는 연결하지 않고 시험이 넘긴 MinIO 포트로만 보낸다.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/paper"
	win "golang.org/x/sys/windows"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unsafe"
)

func main() {
	if !run() {
		os.Exit(1)
	}
}
func run() bool {
	upload := len(os.Args) == 3 && os.Args[2] == "send"
	if len(os.Args) != 2 && !upload {
		return false
	}
	port, err := strconv.Atoi(os.Args[1])
	if err != nil || port < 1024 || port > 65535 {
		return false
	}
	addr := "127.0.0.1:" + strconv.Itoa(port)
	b, err := io.ReadAll(io.LimitReader(os.Stdin, 65537))
	var p paper.Paper
	if err != nil || len(b) > 65536 || json.Unmarshal(b, &p) != nil || p.Store.Endpoint != addr || p.Store.Kind != "s3" || p.Store.Bucket != "noah-test" || p.Store.Prefix != "noah/test/" || !p.Store.Insecure {
		return false
	}
	if upload {
		out, e := os.Stdout.Stat()
		if e != nil || out.Mode()&os.ModeNamedPipe == 0 || p.Password != "" {
			return false
		}
		b = append([]byte("send:"), b...)
	}
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	dir := filepath.Dir(exe)
	ctx, cancel := context.WithTimeout(context.Background(), 280*time.Second)
	defer cancel()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return false
	}
	defer listener.Close()
	c := exec.CommandContext(ctx, filepath.Join(dir, "qemu", "qemu-system-x86_64.exe"), "-L", "qemu/share", "-machine", "pc,accel=tcg", "-cpu", "max", "-rtc", "base=utc", "-smp", "2", "-m", "1024", "-nodefaults", "-no-reboot", "-nic", "none", "-display", "none", "-monitor", "none", "-chardev", "socket,id=wire,host=127.0.0.1,port="+strconv.Itoa(listener.Addr().(*net.TCPAddr).Port), "-device", "virtio-serial-pci", "-device", "virtserialport,chardev=wire,name=noah", "-kernel", "boot/vmlinuz-virt", "-initrd", "ram.cpio", "-append", "console=ttyS0,115200 quiet loglevel=0 panic=1 rdinit=/init")
	c.Dir = dir
	c.Env = []string{"SystemRoot=" + os.Getenv("SystemRoot"), "TEMP=" + dir, "TMP=" + dir, "HOME=" + dir}
	if c.Start() != nil {
		return false
	}
	defer func() { c.Process.Kill(); c.Wait() }()
	listener.SetDeadline(time.Now().Add(20 * time.Second))
	in, err := listener.AcceptTCP()
	if err != nil {
		return false
	}
	defer in.Close()
	if !owned(in, uint32(c.Process.Pid)) {
		return false
	}
	deadline, _ := ctx.Deadline()
	in.SetDeadline(deadline)
	scanner := bufio.NewScanner(in)
	scanner.Buffer(nil, 16<<20)
	transport := &http.Transport{DisableCompression: true}
	defer transport.CloseIdleConnections()

	sent := false
	for scanner.Scan() {
		line := scanner.Text()
		if !sent {
			if line == "NOAHREADY" {
				fmt.Fprintln(in, base64.StdEncoding.EncodeToString(b))
				sent = true
			}
			continue
		}
		if strings.HasPrefix(line, "FAIL ") {
			if n, e := strconv.Atoi(line[5:]); e == nil && n >= 1 && n <= 14 {
				fmt.Fprintln(os.Stderr, n)
			}
			return false
		}
		if len(line) < 2 || line == "FAIL" {
			return false
		}
		frame, e := base64.StdEncoding.DecodeString(line[1:])
		if e != nil {
			return false
		}
		if line[0] == 'R' {
			if !json.Valid(frame) {
				return false
			}
			_, e = os.Stdout.Write(frame)
			return e == nil
		}
		if line[0] != 'Q' {
			return false
		}
		req, e := http.ReadRequest(bufio.NewReader(bytes.NewReader(frame)))
		if e != nil || !allowed(req, upload) {
			return false
		}
		req.RequestURI = ""
		req.URL.Scheme = "http"
		req.URL.Host = addr
		resp, e := transport.RoundTrip(req.WithContext(ctx))
		if e != nil {
			return false
		}
		var body bytes.Buffer
		e = resp.Write(&body)
		resp.Body.Close()
		if e != nil || body.Len() > 10<<20 {
			return false
		}
		if _, e = fmt.Fprintln(in, base64.StdEncoding.EncodeToString(body.Bytes())); e != nil {
			return false
		}
	}
	return false
}

// 별도 발신 시험만 빈 시험 버킷의 지정된 접두사에 새 조각을 쓸 수 있다.
func allowed(r *http.Request, upload bool) bool {
	const bucket = "/noah-test"
	if r.Host != "127.0.0.1:17865" || r.URL.IsAbs() || r.URL.User != nil || strings.Contains(r.URL.Path, "..") {
		return false
	}
	switch r.Method {
	case "HEAD", "GET":
		return r.URL.Path == bucket || strings.HasPrefix(r.URL.Path, bucket+"/")
	case "PUT":
		return upload && strings.HasPrefix(r.URL.Path, bucket+"/noah/test/") && r.URL.RawQuery == "" && r.ContentLength >= 0 && r.ContentLength <= 5<<20
	}
	return false
}

func owned(c *net.TCPConn, pid uint32) bool {
	proc := win.NewLazySystemDLL("iphlpapi.dll").NewProc("GetExtendedTcpTable")
	var size uint32
	var data []byte
	for range 3 {
		var ptr uintptr
		if len(data) > 0 {
			ptr = uintptr(unsafe.Pointer(&data[0]))
		}
		code, _, _ := proc.Call(ptr, uintptr(unsafe.Pointer(&size)), 0, win.AF_INET, 5, 0)
		if code == uintptr(win.ERROR_INSUFFICIENT_BUFFER) && size <= 16<<20 {
			data = make([]byte, size)
			continue
		}
		if code != 0 || len(data) < 4 {
			return false
		}
		for i := 0; i < int(binary.LittleEndian.Uint32(data)) && 4+(i+1)*24 <= len(data); i++ {
			r := data[4+24*i:]
			if binary.LittleEndian.Uint32(r[20:]) == pid && binary.LittleEndian.Uint32(r) == 5 && net.IP(r[4:8]).IsLoopback() && net.IP(r[12:16]).IsLoopback() && int(binary.BigEndian.Uint16(r[8:])) == c.RemoteAddr().(*net.TCPAddr).Port && int(binary.BigEndian.Uint16(r[16:])) == c.LocalAddr().(*net.TCPAddr).Port {
				return true
			}
		}
		break
	}
	return false
}
