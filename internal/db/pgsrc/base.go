package pgsrc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgroom"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgsum"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/proc"
)

// 전체 사본 폴더 안의 자리.
const (
	DataDir = "data" // DB의 데이터 폴더
	SpaceIn = "ts"   // 표 공간. 번호마다 폴더 하나
	ConfDir = "conf" // 설정 파일과 설정 값
)

var oid = regexp.MustCompile(`^[0-9]{1,10}$`)

// Base 는 DB를 켜 둔 채 통째로 뜨고, 뜬 것이 온전한지 PostgreSQL의 도구로 확인한다. into는 비어 있는 폴더다.
func (s Source) Base(ctx context.Context, in Info, into engine.EmptyDir, fast bool) (notes []string, err error) {
	if err := into.Recheck(); err != nil {
		return nil, err
	}
	root := into.Path()
	data := filepath.Join(root, DataDir)
	args := append(s.at(), "--pgdata="+data, "--format=plain", "--wal-method=stream", "--manifest-checksums=SHA256", "--label=drc")
	if args = append(args, "--checkpoint=spread"); fast {
		args[len(args)-1] = "--checkpoint=fast"
	}
	c, err := s.dial(ctx, home)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	rows, err := c.Rows(ctx, `select oid::text, pg_tablespace_location(oid) from pg_tablespace where spcname not in ('pg_default','pg_global')`)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if !oid.MatchString(r[0]) { // 서버가 준 글자로 폴더 이름을 만든다. "../"가 올 수 있다
			return nil, fmt.Errorf("%w: 서버가 준 표 공간의 번호가 이상합니다", engine.ErrUnknown)
		}
		esc := strings.NewReplacer(`\`, `\\`, `=`, `\=`)
		args = append(args, "--tablespace-mapping="+esc.Replace(r[1])+"="+esc.Replace(filepath.Join(root, SpaceIn, r[0])))
	}
	if len(rows) > 0 {
		if err := os.Mkdir(filepath.Join(root, SpaceIn), 0o700); err != nil {
			return nil, err
		}
	}
	r, err := proc.Run(ctx, proc.Cmd{Path: filepath.Join(s.BinDir, "pg_basebackup"), Args: args, Env: s.env(), Dir: root, Write: []string{root}})
	if err != nil {
		return nil, err
	}
	if r.Code != 0 {
		return nil, engine.Detail(fail(r.Stderr), r.Stderr)
	}
	if err := pgroom.Verify(ctx, s.BinDir, data); err != nil {
		return nil, err
	}
	return s.confs(ctx, c, in, filepath.Join(root, ConfDir))
}

// fail 은 PostgreSQL 도구의 말을 우리 오류의 이름으로 바꾼다. 모르면 모른다고 한다.
func fail(said string) error {
	for _, k := range []struct {
		say string
		err error
	}{
		{"No space left", engine.ErrFull}, {"password authentication failed", engine.ErrDenied}, {"no pg_hba.conf entry", engine.ErrDenied}, {"permission denied", engine.ErrDenied},
		{"no password supplied", engine.ErrDenied}, {"Peer authentication failed", engine.ErrDenied}, {"Connection refused", engine.ErrUnreachable}, {"could not connect", engine.ErrUnreachable},
		{"No such file or directory", engine.ErrUnreachable}, {"timeout expired", engine.ErrUnreachable}, {"shutting down", engine.ErrUnreachable}, {"starting up", engine.ErrUnreachable},
	} {
		if strings.Contains(said, k.say) {
			return k.err
		}
	}
	return engine.ErrUnknown
}

// Named 는 연결하다 난 오류에 우리 이름을 붙인다. 이미 이름이 있으면 그대로 둔다. 서버의 말에는 비밀번호가 들어 있지 않다.
func Named(err error) error {
	if err == nil || engine.Code(err) != "unknown" || errors.Is(err, ErrLogBroken) {
		return err
	}
	if k := fail(err.Error()); k != engine.ErrUnknown {
		return engine.Detail(k, err.Error())
	}
	return err
}

// confs 는 설정을 함께 담는다. 파일을 못 읽는 계정이면 DB에 물어본 값이라도 담고, 무엇을 못 담았는지 말한다.
func (s Source) confs(ctx context.Context, c *pgsum.Conn, in Info, dir string) (notes []string, err error) {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, err
	}
	rows, err := c.Rows(ctx, `select name, setting, coalesce(unit,''), source from pg_settings where source not in ('default','override','client','session') and context<>'internal' order by name`)
	if err != nil {
		return nil, err
	}
	b, err := json.MarshalIndent(rows, "", " ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), b, 0o600); err != nil {
		return nil, err
	}
	if !s.Addr.Local() { // 다른 컴퓨터가 말한 경로로 이 컴퓨터의 파일을 읽으면 엉뚱한 것을 담는다
		return []string{"다른 컴퓨터의 DB라 설정 파일은 담지 못했습니다. 설정 값은 conf/settings.json에 있습니다"}, nil
	}
	for name, p := range in.Confs {
		if filepath.Ext(p) != ".conf" {
			notes = append(notes, "설정 파일의 이름이 .conf로 끝나지 않아 담지 않았습니다: "+p)
			continue
		}
		if rel, err := filepath.Rel(in.DataDir, p); err == nil && filepath.IsLocal(rel) {
			continue // 데이터 폴더 안에 있어 이미 들어 있다
		}
		if err := copyPlain(p, filepath.Join(dir, name)); err != nil {
			notes = append(notes, "설정 파일을 읽지 못해 담지 못했습니다: "+p)
		}
	}
	if p := filepath.Join(filepath.Dir(in.Confs["postgresql.conf"]), "conf.d"); in.Confs["postgresql.conf"] != "" {
		l, _ := filepath.Glob(filepath.Join(p, "*.conf"))
		for _, f := range l {
			if copyPlain(f, filepath.Join(dir, "conf.d-"+filepath.Base(f))) != nil {
				notes = append(notes, "설정 파일을 읽지 못해 담지 못했습니다: "+f)
			}
		}
	}
	return notes, nil
}

func copyPlain(from, to string) error {
	st, err := os.Stat(from)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Size() > 4<<20 {
		return errors.New("설정 파일이 아닙니다")
	}
	f, err := os.Open(from)
	if err != nil {
		return err
	}
	defer f.Close()
	w, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(w, io.LimitReader(f, 4<<20))
	return errors.Join(err, w.Close())
}

// StartWAL 은 이 전체 사본을 켜는 데 필요한 첫 변경 기록 조각의 이름이다.
func StartWAL(root string) (string, error) {
	b, err := os.ReadFile(filepath.Join(root, DataDir, "backup_label"))
	if err != nil {
		return "", err
	}
	_, s, ok := strings.Cut(string(b), "(file ")
	if s, _, _ = strings.Cut(s, ")"); !ok || !segment(s) {
		return "", fmt.Errorf("backup_label을 읽지 못했습니다")
	}
	return s, nil
}

// segment 는 변경 기록 조각의 이름인지다(16진수 24자).
func segment(s string) bool {
	return len(s) == 24 && strings.Trim(s, "0123456789ABCDEF") == ""
}
