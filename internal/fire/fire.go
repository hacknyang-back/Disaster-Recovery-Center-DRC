//go:build linux

// Package fire 는 "사무실이 불탔다"를 흉내 낸다. 새 컴퓨터 노릇을 하는 칸을 만들고, 그 안에는 고른 것만 보이게 한다.
// 시험과 5분 시연에만 쓴다. 제품의 프로그램에는 들어가지 않는다.
package fire

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

// ErrNotSealed 는 옛것이 보이거나, 안 보이는지 확인하지 못했다는 뜻이다. 이때는 시험을 시작하지 않는다.
var ErrNotSealed = errors.New("새 컴퓨터에서 옛것이 보이거나, 안 보이는지 확인하지 못했습니다")

// NewPC 는 새 컴퓨터다. 보이는 것은 운영체제(읽기만), Desk(새 폴더), PG(새로 깐 PostgreSQL. 읽기만)뿐이다.
type NewPC struct {
	Desk string   // 새 컴퓨터의 유일한 폴더. 안에서는 /home/new
	PG   string   // PostgreSQL을 깐 폴더(bin의 윗폴더). 안에서는 /opt/pg. 비우면 없다
	Gone []string // 읽을 수 없어야 하는 옛것. 켜기 전에 하나씩 정말 읽어 본다
}

const (
	Home  = "/home/new"
	PGBin = "/opt/pg/bin"
)

// 바깥에서 관리자인 척하며 자리를 짠 다음(진짜 관리자가 아니다), 원래 계정으로 돌아가 확인하고 켠다.
const stage = `set -eu
desk=$1 pg=$2 uid=$3 gid=$4; shift 4
R=$desk/.root; mkdir -p "$R"
mount --make-rprivate /
mount -t tmpfs -o mode=755 new "$R"
cd "$R"; mkdir -p proc dev tmp home/new opt/pg old
for d in usr etc; do mkdir $d; mount --rbind /$d $d; mount -o remount,bind,ro $d; done
for d in bin sbin lib lib64; do if [ -L /$d ]; then ln -s "$(readlink /$d)" $d; elif [ -d /$d ]; then mkdir $d; mount --rbind /$d $d; mount -o remount,bind,ro $d; fi; done
mount --rbind /proc proc; mount --rbind /dev dev; chmod 1777 tmp
mount --bind "$desk" home/new
if [ -n "$pg" ]; then mount --bind "$pg" opt/pg; mount -o remount,bind,ro opt/pg; fi
/usr/sbin/pivot_root . old; cd /; umount -l /old; rmdir /old
exec unshare -U --map-user="$uid" --map-group="$gid" /bin/bash -c '
n=$1; shift
for ((i=0;i<n;i++)); do
  if [ -e "$1" ] || head -c1 "$1" >/dev/null 2>&1 || ls "$1" >/dev/null 2>&1; then echo "보임: $1" >&2; exit 97; fi; shift
done
[ "$(ls -A /home)" = new ] && [ -w /home/new ] || { echo "새 폴더가 이상함" >&2; exit 97; }
echo sealed >&3; exec 3>&-
cd /home/new; exec "$@"' new "$@"`

// Run 은 새 컴퓨터에서 프로그램 하나를 켠다. 환경 변수는 비어 있고, HOME은 새 폴더다.
func (p NewPC) Run(ctx context.Context, in io.Reader, out io.Writer, args ...string) error {
	if len(p.Gone) == 0 {
		return fmt.Errorf("%w: 무엇이 안 보여야 하는지 적지 않았습니다", ErrNotSealed)
	}
	for _, g := range p.Gone { // 바깥에서도 못 읽는 것을 "가려졌다"고 세지 않는다
		if _, err := os.Lstat(g); err != nil {
			return fmt.Errorf("%w: 바깥에 %s가 없어 가려졌는지 알 수 없습니다", ErrNotSealed, g)
		}
	}
	desk, err := filepath.EvalSymlinks(p.Desk)
	if err != nil {
		return err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	a := []string{"-rm", "/bin/bash", "-c", stage, "stage", desk, p.PG, strconv.Itoa(os.Getuid()), strconv.Itoa(os.Getgid()), strconv.Itoa(len(p.Gone))}
	a = append(append(a, p.Gone...), args...)
	runtime.LockOSThread() // 부모가 죽으면 함께 죽는 설정은 스레드에 묶인다. 다른 일이 이 스레드를 버리면 새 컴퓨터도 꺼진다
	defer runtime.UnlockOSThread()
	c := exec.CommandContext(ctx, "/usr/bin/unshare", a...)
	c.Env = []string{"HOME=" + Home, "PATH=/usr/bin:/bin", "LANG=C.UTF-8"}
	c.Stdin, c.ExtraFiles = in, []*os.File{w}
	c.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	var errs bytes.Buffer
	c.Stdout, c.Stderr = out, io.MultiWriter(&errs, out)
	if err := c.Start(); err != nil {
		_ = w.Close()
		return fmt.Errorf("%w: %v", ErrNotSealed, err)
	}
	_ = w.Close()
	said, _ := io.ReadAll(io.LimitReader(r, 64))
	err = c.Wait()
	if strings.TrimSpace(string(said)) != "sealed" {
		return fmt.Errorf("%w: %v %s", ErrNotSealed, err, strings.TrimSpace(errs.String()))
	}
	return err
}
