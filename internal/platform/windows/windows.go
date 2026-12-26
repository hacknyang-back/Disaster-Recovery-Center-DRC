//go:build windows

// Package windows 는 운영체제 약속의 Windows 쪽이다. 0.3에서 Windows 자리가 채운다.
// 아직 안 되는 것은 ErrNotYet으로 답한다. 된 척하지 않는다.
package windows

import (
	"context"
	"net"
	"os"
	"runtime"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/proc"
)

type Windows struct{ Secrets string }

func (Windows) Describe() platform.HostInfo {
	n, _ := os.Hostname()
	return platform.HostInfo{OS: "windows", Name: n, CPUs: runtime.NumCPU()}
}
func (Windows) CheckInstall(string) []platform.Problem {
	return []platform.Problem{{Code: "not_yet", Text: "Windows의 폴더 권한 확인은 0.3에서 만듭니다"}}
}
func (Windows) SaveSecret(string, []byte) error               { return platform.ErrNotYet }
func (Windows) LoadSecret(string) ([]byte, error)             { return nil, platform.ErrNotYet }
func (Windows) DeleteSecret(string) error                     { return platform.ErrNotYet }
func (Windows) LiveDBPaths(context.Context) []platform.DBPath { return nil }
func (Windows) Freeze(context.Context, string) (platform.Frozen, error) {
	return platform.Frozen{}, platform.ErrNotYet
}
func (Windows) Sandbox(context.Context, platform.SandboxSpec) (proc.Result, error) {
	return proc.Result{Code: -1}, platform.ErrNoIsolation
}
func (Windows) ListenLocal(string) (net.Listener, error)            { return nil, platform.ErrNotYet }
func (Windows) DialLocal(context.Context, string) (net.Conn, error) { return nil, platform.ErrNotYet }
func (Windows) FreeBytes(string) (int64, error)                     { return 0, platform.ErrNotYet }
func (Windows) DiskBytes(string) (int64, error)                     { return 0, platform.ErrNotYet }
func (Windows) Forget(context.Context, string)                      {}
func (Windows) SameDisk(string, string) string                      { return "unknown" }
