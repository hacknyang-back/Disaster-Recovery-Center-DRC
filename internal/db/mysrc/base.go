package mysrc

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/dbsrc"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/mylog"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/myroom"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/proc"
)

// Base 는 DB를 켜 둔 채 통째로 뜬다. 뜬 것은 아직 켤 수 없다: 뜨는 동안 바뀐 것을 맞추는 일(prepare)은 되살릴 때 하고, 그 시간도 목표 시간에 넣는다.
func (s Source) Base(ctx context.Context, in dbsrc.Info, into engine.EmptyDir, fast bool) (notes []string, err error) {
	if err := into.Recheck(); err != nil {
		return nil, err
	}
	root := into.Path()
	data := filepath.Join(root, myroom.DataDir)
	p, err := s.programs(ctx)
	if err != nil {
		return nil, err
	}
	args := []string{"--no-defaults"}
	if s.Kind == "mysql" { // 이 도구는 비밀번호를 환경 변수로 받지 않는다. 명령줄에 적으면 모두에게 보이므로, 우리만 읽는 파일로 주고 곧 지운다
		f := filepath.Join(filepath.Dir(root), "login.cnf")
		q := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
		if strings.ContainsAny(s.Addr.Password+s.Addr.User, "\n\r\x00") {
			return nil, engine.ErrDenied
		}
		if err := os.WriteFile(f, []byte("[client]\npassword=\""+q.Replace(s.Addr.Password)+"\"\n"), 0o600); err != nil {
			return nil, err
		}
		defer os.Remove(f)
		gone := time.AfterFunc(20*time.Second, func() { _ = os.Remove(f) })
		defer gone.Stop()
		args = []string{"--defaults-file=" + f, "--no-version-check"}
	}
	// 모든 표를 잠깐 잠그는 때가 있다(InnoDB가 아닌 표를 뜰 때). 오래 도는 물음이 있을 때 잠그면 뒤에 온 업무가 모두 기다리므로, 끝나기를 먼저 기다린다
	args = append(args, "--backup", "--target-dir="+data, "--ftwrl-wait-timeout=300", "--ftwrl-wait-threshold=2", "--ftwrl-wait-query-type=ALL")
	if s.Kind == "mariadb" { // 마지막에 끝내기(commit)를 막아 두고 이 간격만큼 기다린다. 기본값(1초)이면 운영의 쓰기가 1초쯤 멈춘다
		args = append(args, "--log-copy-interval=50")
	}
	args = append(args, s.login()...)
	env := s.env(p.Backup)
	if s.Kind == "mysql" {
		env = append(env, "MYSQL_PWD=")
	}
	r, err := proc.Run(ctx, proc.Cmd{Path: p.Backup, Args: args, Env: env, Dir: root, Write: []string{root}})
	if err != nil {
		return nil, err
	}
	if r.Code != 0 || !strings.Contains(r.Stderr, "completed OK!") { // 종료 코드가 0이어도 끝까지 했다는 말이 없으면 믿지 않는다
		return nil, engine.Detail(dbsrc.Fail(r.Stderr), last(r.Stderr, 4000))
	}
	if _, err := myroom.StartPos(data); err != nil {
		return nil, engine.Detail(engine.ErrCorrupt, err.Error())
	}
	conf := filepath.Join(root, myroom.ConfDir)
	if err := os.Mkdir(conf, 0o700); err != nil {
		return nil, err
	}
	if err := s.confs(ctx, conf); err != nil {
		return nil, err
	}
	c, err := myroom.Common(in.Server)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(conf, myroom.ConfName), []byte(c), 0o600); err != nil {
		return nil, err
	}
	return []string{"설정 파일(my.cnf)은 담지 않았습니다. 기본값과 다른 설정의 값이 conf/settings.json에 있습니다"}, myroom.WriteList(root)
}

func last(s string, n int) string { return s[max(0, len(s)-n):] }

// 값을 적어도 되는 설정의 이름이다. 비밀번호나 열쇠를 받는 설정도 있어, 아는 것만 값을 적고 나머지는 이름만 남긴다.
var (
	shown  = regexp.MustCompile(`^(innodb|character_set|collation|max|min|table|thread|sort|join|tmp|read|key_buffer|binlog|log_bin$|expire|lower_case|default|time_zone|system_time_zone|transaction|tx|wait|interactive|port$|server_id$|gtid|query_cache|aria|myisam|net|lock|group_concat|event_scheduler|explicit|long_query|slow_query|back_log|open_files|local_infile|sync|optimizer|concurrent|sql_mode|bulk|eq_range|ft|histogram|internal_tmp|preload|range|skip|updatable|windowing|datadir|log_output|log_warnings|log_error_verbosity|old|performance_schema$|autocommit)`)
	hidden = regexp.MustCompile(`password|passwd|secret|token|credential|authentication|private|_key_|proxy|user`)
)

// confs 는 기본값과 다른 설정을 값으로 담는다. 설정 파일에는 비밀번호가 적혀 있을 수 있어 담지 않는다.
func (s Source) confs(ctx context.Context, dir string) error {
	c, err := s.dial(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	q := `select v.variable_name, v.variable_value, i.variable_source from performance_schema.global_variables v join performance_schema.variables_info i using (variable_name) where i.variable_source<>'COMPILED' order by 1`
	if c.Maria {
		q = `select lower(variable_name), global_value, global_value_origin from information_schema.system_variables where global_value_origin<>'COMPILE-TIME' and global_value is not null order by 1`
	}
	rows, err := c.Rows(ctx, q)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if !shown.MatchString(r[0]) || hidden.MatchString(r[0]) {
			r[1] = "(노아가 적지 않음)"
		}
	}
	b, err := json.MarshalIndent(rows, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "settings.json"), b, 0o600)
}

// BaseFrom 은 이 전체 사본에 이어 돌릴 첫 조각이다.
func (s Source) BaseFrom(root string) (string, error) {
	p, err := myroom.StartPos(filepath.Join(root, myroom.DataDir))
	if err != nil {
		return "", err
	}
	return mylog.First(p.File), nil
}
