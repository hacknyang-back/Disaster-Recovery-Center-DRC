// build 는 Windows의 배포 파일 셋을 만든다. 같은 코드에서는 언제나 같은 파일이 나온다. 리눅스에서도 만들 수 있다.
//
//	go run ./packaging/windows/build -version 0.3.0 -engine 엔진폴더 -out dist
//
// 엔진폴더에는 kopia.exe와 KOPIA-LICENSE.txt가 있어야 한다(packaging/windows/engine.ps1이 받아 온다). SHA-256이 third_party/engine.json과 다르면 멈춘다.
package main

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const module = "github.com/hacknyang-back/Disaster-Recovery-Center-DRC"

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "만들지 못했습니다:", err)
		os.Exit(1)
	}
}

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func main() {
	exeOnly := flag.Bool("exe-only", false, "개발 시험용 실행 파일 세 개만 만듭니다")
	v := flag.String("version", "", "버전(예: 0.3.0)")
	engine := flag.String("engine", "", "엔진이 있는 폴더")
	out := flag.String("out", "dist", "둘 곳")
	flag.Parse()
	if *v == "" || *engine == "" {
		flag.Usage()
		os.Exit(2)
	}
	var pins struct {
		Windows struct {
			SHA256 string `json:"sha256"`
		} `json:"windows/amd64"`
	}
	b, err := os.ReadFile("third_party/engine.json")
	must(err)
	must(json.Unmarshal(b, &pins))
	read := func(p string) []byte { b, err := os.ReadFile(p); must(err); return b }
	kopia := read(filepath.Join(*engine, "kopia.exe"))
	if got := sum(kopia); got != pins.Windows.SHA256 {
		must(fmt.Errorf("엔진의 SHA-256이 다릅니다: %s", got))
	}
	tmp, err := os.MkdirTemp("", "noah-build-")
	must(err)
	defer os.RemoveAll(tmp)
	build := func(name, pkg, flags string) []byte {
		at := filepath.Join(tmp, name)
		c := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-ldflags", "-s -w -buildid= "+flags, "-o", at, pkg)
		c.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=windows", "GOARCH=amd64", "GOAMD64=v1")
		c.Stdout, c.Stderr = os.Stderr, os.Stderr
		must(c.Run())
		return read(at)
	}
	ver := "-X " + module + "/internal/app.Version=" + *v
	files := map[string][]byte{
		"drc.exe":                  build("drc.exe", "./cmd/drc", ver),
		"drc-fetch.exe":            build("drc-fetch.exe", "./cmd/drc-fetch", ver),
		"drc-drill.exe":            build("drc-drill.exe", "./cmd/drc-drill", ver),
		"engine/kopia.exe":         kopia,
		"engine/KOPIA-LICENSE.txt": read(filepath.Join(*engine, "KOPIA-LICENSE.txt")),
		"LICENSE.txt":              read("LICENSE"),
		"THIRD_PARTY.md":           read("third_party/THIRD_PARTY.md"),
	}
	must(os.MkdirAll(*out, 0o755))
	if *exeOnly {
		for _, name := range []string{"drc.exe", "drc-fetch.exe", "drc-drill.exe"} {
			must(os.WriteFile(filepath.Join(*out, name), files[name], 0755))
		}
		return
	}
	var sums strings.Builder
	save := func(name string, b []byte) {
		must(os.WriteFile(filepath.Join(*out, name), b, 0o644))
		fmt.Fprintf(&sums, "%s  %s\n", sum(b), name)
	}
	name := "noah-" + *v + "-windows-amd64"
	save(name+".zip", pack(files, name+"/"))

	files["noah-service.exe"] = build("noah-service.exe", "./packaging/windows/service", ver)
	files["noah-open.exe"] = build("noah-open.exe", "./packaging/windows/open", "-H windowsgui")
	set := " -X main.version=" + *v
	files["noah-setup.exe"] = build("noah-setup.exe", "./packaging/windows/setup", "-H windowsgui"+set) // 묶음이 없다. 지울 때만 쓴다
	all := pack(files, "")
	stub := build("setup.exe", "./packaging/windows/setup", fmt.Sprintf("-H windowsgui%s -X main.payloadSize=%d -X main.payloadSHA=%s", set, len(all), sum(all)))
	save("noah-setup-"+*v+".exe", append(stub, all...))
	must(os.WriteFile(filepath.Join(*out, "SHA256SUMS-windows"), []byte(sums.String()), 0o644))
	fmt.Print(sums.String())
}

func pack(files map[string][]byte, under string) []byte {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	z.RegisterCompressor(zip.Deflate, func(w io.Writer) (io.WriteCloser, error) { return flate.NewWriter(w, flate.BestCompression) })
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		h := &zip.FileHeader{Name: under + n, Method: zip.Deflate, Modified: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)}
		h.SetMode(0o755)
		w, err := z.CreateHeader(h)
		must(err)
		_, err = w.Write(files[n])
		must(err)
	}
	must(z.Close())
	return b.Bytes()
}
