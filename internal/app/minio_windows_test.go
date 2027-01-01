package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/s3"
)

// 매번 새 저장소와 계정을 만든다. 기존 서버 주소나 mc 설정은 받지 않는다.
func localMinio(t *testing.T) FarSpec {
	t.Helper()
	q, _, _ := controlledMinio(t, true)
	return q
}
func controlledMinio(t *testing.T, locked bool) (FarSpec, func(), func(string)) {
	t.Helper()
	server, client := os.Getenv("DRC_TEST_MINIO"), os.Getenv("DRC_TEST_MC")
	if server == "" || client == "" {
		t.Skip("NOT RUN: DRC_TEST_MINIO와 DRC_TEST_MC에 시험 프로그램 경로가 필요합니다")
	}
	d := t.TempDir()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	must(t, err)
	addr := l.Addr().String()
	must(t, l.Close())
	root := KeyPair{rand.Text(), rand.Text()}
	env := []string{"USERPROFILE=" + d, "HOME=" + d, "APPDATA=" + d, "LOCALAPPDATA=" + d, "TEMP=" + d, "TMP=" + d,
		"GOMAXPROCS=2", "GOMEMLIMIT=384MiB", "MINIO_BROWSER=off", "MINIO_UPDATE=off", "MINIO_ROOT_USER=" + root.Access, "MINIO_ROOT_PASSWORD=" + root.Secret}
	endpoint := "http://" + addr
	var cmd *exec.Cmd
	stop := func() {
		if cmd != nil && cmd.Process != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			cmd = nil
		}
	}
	t.Cleanup(stop)
	start := func() {
		stop()
		cmd = exec.Command(server, "server", "--address", addr, filepath.Join(d, "data"))
		cmd.Dir, cmd.Env = d, env
		must(t, cmd.Start())

		hc := http.Client{Timeout: time.Second}
		for deadline := time.Now().Add(45 * time.Second); ; {
			r, err := hc.Get(endpoint + "/minio/health/ready")
			if err == nil {
				r.Body.Close()
				if r.StatusCode == http.StatusOK {
					break
				}
			}
			if time.Now().After(deadline) {
				t.Fatal("시험 저장소가 열리지 않았다", err)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	start()
	mc := func(args ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		c := exec.CommandContext(ctx, client, append([]string{"--config-dir", filepath.Join(d, "mc"), "--no-color"}, args...)...)
		c.Dir, c.Env = d, env
		if err := c.Run(); err != nil {
			t.Fatalf("mc %s: %v", args[0], err)
		}
	}
	q := FarSpec{Bucket: "noah-test", Prefix: "noah/test/", Region: "us-east-1", Endpoint: addr, Insecure: true}
	mc("alias", "set", "test", endpoint, root.Access, root.Secret, "--api", "S3v4", "--path", "on")
	if locked {
		mc("mb", "--with-lock", "test/"+q.Bucket)
		mc("retention", "set", "--default", "COMPLIANCE", "30d", "test/"+q.Bucket)
	} else {
		mc("mb", "test/"+q.Bucket)
		mc("version", "enable", "test/"+q.Bucket)
	}
	for role, k := range map[string]*KeyPair{"up": &q.Up, "read": &q.Read, "lock": &q.Lock, "clean": &q.Clean} {
		*k = KeyPair{rand.Text(), rand.Text()}
		policy := fmt.Sprintf("noah-%s", role)
		file := filepath.Join(d, policy+".json")
		must(t, os.WriteFile(file, []byte(s3.UserPolicy(role, q.Bucket, q.Prefix)), 0600))
		mc("admin", "user", "add", "test", k.Access, k.Secret)
		mc("admin", "policy", "create", "test", policy, file)
		mc("admin", "policy", "attach", "test", policy, "--user", k.Access)
	}
	return q, start, func(key string) {
		if !filepath.IsLocal(key) || filepath.Base(key) != key || key == "" {
			t.Fatal("시험 버킷의 조각만 허용")
		}
		broken := filepath.Join(d, "corrupt")
		must(t, os.WriteFile(broken, []byte("synthetic-damage"), 0600))
		mc("cp", broken, "test/"+q.Bucket+"/"+q.Prefix+key)
	}
}

func measureFar(t *testing.T, o *office, q FarSpec, kbps int) string {
	var v struct{ ID string }
	must(t, o.web("POST", "/api/far", map[string]any{"endpoint": "http://" + q.Endpoint, "region": q.Region, "bucket": q.Bucket, "prefix": q.Prefix, "up": q.Up, "read": q.Read, "lock": q.Lock, "kbps": kbps}, &v))
	return v.ID
}
func measuredJob(t *testing.T, o *office, path string, in any) Job {
	t.Helper()
	j := o.job("/api/"+path, in)
	if j.Error != "" {
		t.Fatal(path, j.Error)
	}
	return j
}

// 제품의 삭제 API는 검사 파일만 다룬다. 여기서는 이 시험이 만든 버킷에서
// 판을 지정하지 않은 삭제가 숨김 표시를 남기는지 확인한다.
func hideTestObject(t *testing.T, q FarSpec, k KeyPair, name string, want int) {
	t.Helper()
	host, _, err := net.SplitHostPort(q.Endpoint)
	if err != nil || host != "127.0.0.1" || q.Bucket != "noah-test" {
		t.Fatal("로컬 시험 저장소만 허용")
	}
	req, err := http.NewRequestWithContext(t.Context(), "DELETE", "http://"+q.Endpoint+"/"+q.Bucket+"/"+q.Prefix+name, nil)
	must(t, err)
	s3.Sign(req, q.Region, k.Access, k.Secret, fmt.Sprintf("%x", sha256.Sum256(nil)), time.Now().UTC())
	res, err := http.DefaultTransport.RoundTrip(req)
	must(t, err)
	defer res.Body.Close()
	if res.StatusCode != want {
		t.Fatalf("삭제: %s", res.Status)
	}
}
