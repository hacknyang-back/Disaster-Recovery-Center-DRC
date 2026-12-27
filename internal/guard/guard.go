//go:build linux

// Package guard 는 일꾼이 멈췄을 때 운영 DB를 지킨다. 우리 슬롯 때문에 DB 디스크에 변경 기록이 쌓여 위험해지면 그 슬롯만 지운다.
// 백업보다 운영이 먼저다. 지우면 시점 복구가 거기서 끊기고, 일꾼이 알아채 빨갛게 알린 다음 전체를 다시 뜬다.
package guard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/dbsrc"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgsrc"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform"
)

const (
	held = 64 << 20 // 슬롯이 이만큼도 붙들고 있지 않으면 디스크가 찬 것은 우리 탓이 아니다. 지워도 비지 않으니 백업만 끊긴다
)

// free 는 DB 데이터가 있는 디스크의 빈자리(%)와, 그것이 위험한 만큼인지다. 변경 기록이 다른 디스크에 있으면 둘 가운데 적은 쪽이다.
func free(data string) (pct int, low bool, err error) {
	pct = 101
	for _, p := range []string{data, filepath.Join(data, "pg_wal")} {
		var s syscall.Statfs_t
		if e := syscall.Statfs(p, &s); e != nil { // DB 폴더의 안은 다른 계정이 볼 수 없는 것이 보통이다
			err = errors.Join(err, e)
		} else if s.Blocks > 0 {
			pct = min(pct, int(s.Bavail*100/s.Blocks))
			low = low || int64(s.Bavail)*s.Bsize < core.DiskFloor(int64(s.Blocks)*s.Bsize, true)
		}
	}
	if pct > 100 {
		return 0, false, err
	}
	return pct, low, nil
}

// Look 은 한 번 보고, 위험하면 우리 슬롯을 지운다. 지운 항목의 번호를 준다. 저장소와 기록에는 손대지 않는다.
func Look(ctx context.Context, home string, plat platform.Platform, say func(string)) (cut []string, err error) {
	b, err := os.ReadFile(filepath.Join(home, "target.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil // 아직 쓰지 않는다
	}
	if err != nil {
		return nil, err
	}
	t, err := core.ParseTarget(b)
	if err != nil {
		return nil, err
	}
	for _, it := range t.Items {
		if it.Kind != "postgres" || it.DB == nil || it.DB.DataDir == "" { // MariaDB와 MySQL에는 우리가 붙들어 두는 것이 없다. // 다른 컴퓨터의 DB는 디스크를 볼 수 없다. 그쪽은 max_slot_wal_keep_size가 지킨다
			continue
		}
		pct, low, e := free(it.DB.DataDir)
		if e != nil {
			err = errors.Join(err, fmt.Errorf("%s: DB 디스크의 빈자리를 보지 못했습니다: %w", it.Label(), e))
			continue
		}
		if !low {
			continue
		}
		pw, e := plat.LoadSecret(dbsrc.SecretName(it.ID))
		if e != nil {
			err = errors.Join(err, e)
			continue
		}
		c, stop := context.WithTimeout(ctx, 30*time.Second)
		n, e := pgsrc.Of(*it.DB, string(pw), it.ID).Relieve(c, held)
		stop()
		switch {
		case e != nil:
			err = errors.Join(err, fmt.Errorf("%s: %w", it.Label(), e))
		case n > 0:
			cut = append(cut, it.ID)
			say(fmt.Sprintf("%s: DB 디스크의 빈자리가 %d%%라 노아의 슬롯을 지웠습니다(붙들고 있던 변경 기록 %dMB). 시점 복구가 여기서 끊깁니다. 일꾼이 켜지면 전체를 다시 뜹니다", it.Label(), pct, n>>20))
		}
	}
	return cut, err
}

// Release 는 프로그램을 지우기 전에 우리 슬롯을 모두 지운다. 못 지운 것은 관리자가 칠 명령을 말한다: 남으면 운영 DB의 디스크가 찬다.
func Release(ctx context.Context, home string, plat platform.Platform, say func(string)) (left int) {
	b, err := os.ReadFile(filepath.Join(home, "target.json"))
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	t, err := core.ParseTarget(b)
	if err != nil {
		say("설정을 읽지 못해 DB에 남은 노아의 자리(복제 슬롯)를 지우지 못했습니다. DB마다 관리자가 확인하세요: SELECT slot_name FROM pg_replication_slots WHERE slot_name LIKE 'drc\\_%';")
		return 1
	}
	for _, it := range t.Items {
		if it.DB == nil || it.Kind != "postgres" {
			continue
		}
		pw, _ := plat.LoadSecret(dbsrc.SecretName(it.ID))
		src := pgsrc.Of(*it.DB, string(pw), it.ID)
		c, stop := context.WithTimeout(ctx, 20*time.Second)
		if err := src.DropSlot(c); err != nil {
			left++
			say(fmt.Sprintf("%s: DB에 남은 노아의 자리(복제 슬롯)를 지우지 못했습니다. 그대로 두면 DB의 디스크가 찰 수 있으니 관리자가 이 명령을 치세요: SELECT pg_drop_replication_slot('%s');", it.Label(), src.Slot))
		}
		stop()
	}
	return left
}
