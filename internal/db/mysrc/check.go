// Package mysrc 는 운영 중인 MariaDB와 MySQL에 닿는 단 한 곳이다. 자료를 고치는 명령은 없다. 되살리기와 시험 프로그램은 이것을 가져다 쓸 수 없다(tools/check_paths).
package mysrc

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/dbsrc"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/mylog"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/myroom"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/mysum"
)

type Source struct {
	Kind   string // mariadb, mysql
	Addr   mysum.Addr
	BinDir string // 서버와 판이 같은 프로그램이 있는 폴더
	Tool   string // 백업 도구가 다른 폴더에 있으면 그 자리
	ID     uint32 // 변경 기록을 받을 때 대는 번호. 복제본의 server_id와 겹치면 그 복제가 끊긴다
}

var _ dbsrc.Source = Source{}

// Of 는 항목에 적힌 DB에 붙는 길이다. 번호는 항목마다 다르고, 사람이 복제본에 잘 쓰지 않는 큰 수다.
func Of(kind string, d core.DBConn, password, item string) Source {
	h := sha256.Sum256([]byte("drc " + item + " " + d.Host))
	return Source{Kind: kind, Addr: mysum.Addr{Host: d.Host, Port: d.Port, User: d.User, Password: password}, BinDir: d.BinDir, Tool: d.ToolDir,
		ID: 1<<31 | binary.BigEndian.Uint32(h[:])}
}

// Account 는 관리자가 한 번 붙여 넣을 명령이다. 표를 고치는 권한은 없다.
func Account(kind, password string) string {
	s := "CREATE USER 'drc_backup'@'localhost' IDENTIFIED BY " + mysum.Text(password) + ";\nGRANT " + strings.Join(needs(kind, 9999), ", ") + " ON *.* TO 'drc_backup'@'localhost';"
	return s
}

func needs(kind string, major int) []string {
	l := []string{"SELECT", "RELOAD", "PROCESS", "LOCK TABLES", "REPLICATION SLAVE", "SHOW VIEW", "TRIGGER", "EVENT"}
	if kind == "mysql" {
		return append(l, "REPLICATION CLIENT", "BACKUP_ADMIN", "SHOW_ROUTINE")
	}
	if l = append(l, "BINLOG MONITOR", "SLAVE MONITOR"); major >= 1103 {
		l = append(l, "SHOW CREATE ROUTINE")
	}
	return l
}

func (s Source) dial(ctx context.Context) (*mysum.Conn, error) {
	c, err := mysum.Dial(ctx, s.Addr)
	if err != nil {
		return nil, err
	}
	if c.Maria != (s.Kind == "mariadb") {
		v := c.Ver
		c.Close()
		return nil, fmt.Errorf("%s(이)라고 했는데 서버는 %s입니다", map[bool]string{true: "MariaDB", false: "MySQL"}[s.Kind == "mariadb"], v)
	}
	return c, nil
}

// 되살린 DB를 켤 때 원본과 같아야 하는 설정이다. 자료의 모양이나, 변경 기록을 다시 돌린 결과가 여기에 달려 있다.
var needed = []string{"innodb_page_size", "innodb_data_file_path", "innodb_undo_tablespaces", "lower_case_table_names", "character_set_server", "collation_server",
	"default_storage_engine", "explicit_defaults_for_timestamp", "innodb_default_row_format", "innodb_strict_mode", "max_allowed_packet", "binlog_format", "sql_mode", "time_zone", "system_time_zone"}

func major(v string) int {
	f := strings.SplitN(v, ".", 3)
	if len(f) < 3 {
		return 0
	}
	a, _ := strconv.Atoi(f[0])
	b, _ := strconv.Atoi(f[1])
	return a*100 + b
}

// identity 는 이 서버를 다른 서버와 가르는 이름이다.
func identity(ctx context.Context, c *mysum.Conn) (string, error) {
	if !c.Maria {
		return c.One(ctx, `select @@server_uuid`)
	}
	v, err := c.Vars(ctx, "server_uid", "server_id", "datadir", "port", "socket")
	if err != nil {
		return "", err
	}
	h := sha256.Sum256([]byte(strings.Join([]string{v["server_uid"], v["server_id"], v["datadir"], v["port"], v["socket"]}, "\x00")))
	return hex.EncodeToString(h[:16]), nil
}

func on(v string) bool { return v == "ON" || v == "1" }

// Check 는 접속해서, 백업할 수 있는지와 무엇을 고쳐야 하는지를 본다. 아무것도 바꾸지 않는다.
func (s Source) Check(ctx context.Context) (in dbsrc.Info, out []dbsrc.Finding, err error) {
	c, err := s.dial(ctx)
	if err != nil {
		return in, nil, err
	}
	defer c.Close()
	add := func(code, text, fix string, stop bool) {
		out = append(out, dbsrc.Finding{Code: code, Text: text, Fix: fix, Stop: stop})
	}
	if err = mysum.Fix(ctx, c); err != nil {
		return
	}
	in.Server = core.DBServer{Kind: s.Kind, Version: c.Ver, Major: major(c.Ver)}
	switch m := in.Server.Major; {
	case s.Kind == "mysql" && m != 804:
		add("old_version", "MySQL은 8.4만 됩니다. 이 DB는 "+c.Ver+"입니다", "", true)
	case s.Kind == "mariadb" && (m < 1011 || m > 1108):
		add("old_version", "MariaDB는 10.11부터 11.8까지 됩니다. 이 DB는 "+c.Ver+"입니다", "", true)
	case s.Kind == "mariadb" && m != 1108:
		add("untested_version", "이 판("+c.Ver+")으로는 끝까지 시험해 보지 않았습니다. 시험한 것은 MariaDB 11.8입니다", "", false)
	}
	if len(out) > 0 && out[0].Stop {
		return in, out, nil
	}
	v, err := c.Vars(ctx, append([]string{"log_bin", "datadir", "read_only", "binlog_expire_logs_seconds", "expire_logs_days", "binlog_do_db", "wsrep_on", "innodb_undo_directory",
		"innodb_data_home_dir", "innodb_log_group_home_dir", "innodb_directories", "innodb_flush_log_at_trx_commit", "sync_binlog", "encrypt_binlog", "binlog_encryption", "innodb_encrypt_tables", "innodb_encrypt_log",
		"innodb_redo_log_encrypt", "innodb_undo_log_encrypt", "log_bin_compress", "binlog_row_image", "innodb_force_recovery", "binlog_checksum"}, needed...)...)
	if err != nil {
		return
	}
	in.Server.Settings = map[string]string{}
	for _, k := range needed {
		if x, ok := v[k]; ok {
			in.Server.Settings[k] = x
		}
	}
	in.Server.Settings["zone"] = here()
	if in.Server.System, err = identity(ctx, c); err != nil {
		return
	}
	if in.Databases, err = mysum.Databases(ctx, c); err != nil {
		return
	}
	in.DataDir = strings.TrimSuffix(v["datadir"], "/")

	var me string
	if me, err = c.One(ctx, `select current_user()`); err != nil {
		return
	}
	i := strings.LastIndexByte(me, '@')
	if i < 0 {
		return in, nil, errors.New("내 계정의 이름을 읽지 못했습니다")
	}
	who := "'" + me[:i] + "'@'" + me[i+1:] + "'"
	priv, err := c.Rows(ctx, `select upper(privilege_type) from information_schema.user_privileges where grantee=?`, who)
	if err != nil {
		return
	}
	have := map[string]bool{}
	for _, r := range priv {
		have[r[0]] = true
	}
	var miss []string
	for _, n := range needs(s.Kind, in.Server.Major) {
		if !have[n] {
			miss = append(miss, n)
		}
	}
	if len(miss) > 0 {
		add("no_rights", "백업하는 계정에 권한이 모자랍니다: "+strings.Join(miss, ", "), "GRANT "+strings.Join(miss, ", ")+" ON *.* TO "+who+";", true)
		return in, out, nil // 나머지는 권한이 있어야 보인다
	}
	if have["SUPER"] || have["DROP"] || have["DELETE"] {
		add("superuser", "자료를 고칠 수 있는 계정으로 접속했습니다. 되지만, 읽기만 하는 계정을 따로 만드는 것이 안전합니다", "", false)
	}
	if !on(v["log_bin"]) {
		add("no_binlog", "변경 기록(binlog)이 꺼져 있습니다. 켜지 않으면 어제 밤으로만 되돌릴 수 있습니다. DB를 다시 켜야 합니다", "[mysqld]\nlog_bin = binlog\nbinlog_format = ROW\nserver_id = 1", true)
		return in, out, nil
	}
	replica := `show replica status`
	if c.Maria { // 이름을 붙인 연결까지
		replica = `show all slaves status`
	}
	if r, e := c.Rows(ctx, replica); e != nil {
		return in, nil, e
	} else if len(r) > 0 {
		add("standby", "복제본입니다. 원본에 연결하세요", "", true)
	}
	if on(v["wsrep_on"]) {
		add("galera", "Galera 무리입니다. 아직 지키지 못합니다", "", true)
	}
	st, err := status(ctx, c)
	if err != nil {
		return
	}
	if len(st) > 3 && st[2]+st[3] != "" {
		add("binlog_filter", "변경 기록에 일부 DB만 적히게 되어 있습니다(binlog_do_db, binlog_ignore_db). 빠진 것은 되살릴 수 없습니다. 그 설정을 지우고 DB를 다시 켜세요", "", true)
	}
	if mylog.Number(st[0]) == 0 {
		add("binlog_name", "변경 기록의 이름을 알아볼 수 없습니다: "+st[0], "", true)
	}
	if on(v["encrypt_binlog"]) || on(v["binlog_encryption"]) || v["innodb_encrypt_tables"] != "" && v["innodb_encrypt_tables"] != "OFF" || on(v["innodb_encrypt_log"]) || on(v["innodb_redo_log_encrypt"]) || on(v["innodb_undo_log_encrypt"]) {
		add("encrypted", "DB가 자료를 암호로 잠가 둡니다. 그 열쇠까지 함께 되살리는 일은 아직 하지 않습니다", "", true)
	}
	if n, _ := strconv.Atoi(v["innodb_force_recovery"]); n > 0 {
		add("force_recovery", "innodb_force_recovery가 켜져 있습니다. 깨진 DB를 억지로 켠 상태입니다", "", true)
	}
	if out, err = s.outside(ctx, c, in, v, out); err != nil {
		return
	}
	switch v["binlog_format"] {
	case "ROW":
	case "STATEMENT":
		add("statement", "변경 기록이 줄이 아니라 명령(STATEMENT)으로 적힙니다. 다시 돌리면 원본과 달라질 수 있어, 되살려 봐도 초록이 되지 않습니다", "SET GLOBAL binlog_format = 'ROW';", false)
	default:
		add("mixed", "변경 기록에 명령으로 적히는 것이 섞입니다("+v["binlog_format"]+"). 명령으로 적힌 변경이 하나라도 있으면 되살려 봐도 초록이 되지 않습니다. ROW로 바꾸고 my.cnf에도 적어 두세요", "SET GLOBAL binlog_format = 'ROW';", false)
	}
	if x := v["binlog_row_image"]; x != "" && x != "FULL" {
		add("row_image", "변경 기록에 바뀐 칸만 적힙니다(binlog_row_image="+x+"). 되살리는 데는 문제가 없지만, 기록만 보고 한 줄을 되돌리기는 어렵습니다", "", false)
	}
	keep, _ := strconv.ParseFloat(v["binlog_expire_logs_seconds"], 64)
	if d, _ := strconv.ParseFloat(v["expire_logs_days"], 64); keep == 0 {
		keep = d * 86400
	}
	if keep > 0 && keep < 86400 {
		add("binlog_short", fmt.Sprintf("DB가 변경 기록을 %.0f시간 만에 버립니다. 노아가 그보다 오래 멈추면 기록이 끊겨 전체를 다시 떠야 합니다", keep/3600), "SET GLOBAL binlog_expire_logs_seconds = 259200;", false)
	}
	if v["sync_binlog"] != "1" || v["innodb_flush_log_at_trx_commit"] != "1" {
		add("unsafe_settings", "sync_binlog나 innodb_flush_log_at_trx_commit이 1이 아닙니다. 서버가 갑자기 꺼지면 DB와 변경 기록이 어긋날 수 있습니다. 그러면 노아는 전체를 다시 뜹니다", "", false)
	}
	odd, err := c.Rows(ctx, `select concat(table_schema,'.',table_name) from information_schema.tables where table_schema not in ('information_schema','performance_schema','sys','mysql') and table_type not in ('VIEW','SYSTEM VIEW','TEMPORARY') and coalesce(engine,'')<>'InnoDB' order by 1 limit 6`)
	if err != nil {
		return
	}
	if len(odd) > 0 {
		var l []string
		for _, r := range odd {
			l = append(l, r[0])
		}
		add("not_innodb", "InnoDB가 아닌 표가 있습니다: "+strings.Join(l, ", ")+". 사본에는 들어가지만 한 순간의 모습으로 견줄 수 없어 초록이 되지 않습니다", "ALTER TABLE "+l[0]+" ENGINE=InnoDB;", false)
	}
	if e := readable(in.DataDir); e != nil {
		add("datadir", "DB의 자료 폴더를 읽을 권한이 없습니다("+in.DataDir+"). 백업 도구가 파일을 직접 읽습니다. 노아를 돌리는 사용자를 mysql 무리에 넣고 다시 로그인하세요", "sudo usermod -aG mysql $(whoami)", true)
	} else {
		in.Bytes = size(in.DataDir)
	}
	if _, e := myroom.Look(ctx, s.Kind, in.Server.Major, s.BinDir, s.Tool); e != nil {
		text := e.Error()
		if s.BinDir == "" {
			text = "이 컴퓨터에서 " + myroom.Product(s.Kind, in.Server.Major) + "의 프로그램을 찾지 못했습니다. 프로그램 폴더(mysqld와 mysqlbinlog가 든 폴더)를 적어 주세요"
		}
		if s.Kind == "mysql" {
			text += ". 백업 도구는 Percona XtraBackup 8.4입니다"
		}
		add("programs", text, "", true)
	}
	return in, out, nil
}

// outside 는 자료 폴더 밖에 있거나 잠긴 자료를 찾는다. 함께 되살릴 수 없거나, 되살릴 때 운영의 자리를 건드린다.
func (s Source) outside(ctx context.Context, c *mysum.Conn, in dbsrc.Info, v map[string]string, out []dbsrc.Finding) ([]dbsrc.Finding, error) {
	add := func(text string) {
		out = append(out, dbsrc.Finding{Code: "outside", Text: "자료 폴더 밖에 자료가 있습니다: " + text + ". 함께 뜨지 못합니다", Stop: true})
	}
	for _, k := range []string{"innodb_undo_directory", "innodb_data_home_dir", "innodb_log_group_home_dir"} {
		if p := v[k]; p != "" && filepath.IsAbs(p) && filepath.Clean(p) != filepath.Clean(in.DataDir) {
			add(k + "=" + p)
		}
	}
	for _, p := range strings.Split(v["innodb_data_file_path"], ";") {
		if strings.HasPrefix(p, "/") {
			add("innodb_data_file_path=" + p)
		}
	}
	q := `select path from information_schema.innodb_datafiles where path not like './%' and path not like '%.ibt'`
	if c.Maria {
		q = `select filename from information_schema.innodb_sys_tablespaces where filename not like './%' and filename<>'' and filename like '%/%'`
	}
	rows, err := c.Rows(ctx, q+" limit 5")
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if p := r[0]; filepath.IsAbs(p) && !strings.HasPrefix(p, in.DataDir+"/") || strings.HasPrefix(p, "..") {
			add(p)
		}
	}
	q = `select name from information_schema.innodb_tablespaces where encryption='Y' limit 5`
	if c.Maria {
		q = `select name from information_schema.innodb_tablespaces_encryption where encryption_scheme<>0 limit 5`
	}
	rows, err = c.Rows(ctx, q)
	if err != nil {
		return nil, err
	}
	if len(rows) > 0 {
		out = append(out, dbsrc.Finding{Code: "encrypted", Text: "암호로 잠근 표가 있습니다(" + rows[0][0] + "). 그 열쇠까지 함께 되살리는 일은 아직 하지 않습니다", Stop: true})
	}
	return out, nil
}

// here 는 이 컴퓨터의 시간대다. DB가 이 컴퓨터에 있으므로 서버의 것과 같다.
func here() string {
	if p, err := os.Readlink("/etc/localtime"); err == nil {
		if _, z, ok := strings.Cut(p, "zoneinfo/"); ok {
			return z
		}
	}
	return "UTC"
}

func readable(dir string) error {
	if _, err := os.ReadDir(dir); err != nil {
		return err
	}
	f, err := os.Open(filepath.Join(dir, "ibdata1"))
	if err != nil {
		return err
	}
	return f.Close()
}

// size 는 뜰 자료의 크기다. 변경 기록은 뜨지 않으므로 뺀다.
func size(dir string) (n int64) {
	_ = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if i, err := e.Info(); err == nil && e.Type().IsRegular() && mylog.Number(e.Name()) == 0 {
			n += i.Size()
		}
		return nil
	})
	return
}

// status 는 서버가 지금 쓰고 있는 변경 기록의 이름, 자리, 거르는 설정이다.
func status(ctx context.Context, c *mysum.Conn) ([]string, error) {
	q := `show binary log status`
	if c.Maria {
		q = `show master status`
	}
	r, err := c.Rows(ctx, q)
	if err != nil {
		return nil, err
	}
	if len(r) != 1 || len(r[0]) < 2 {
		return nil, errors.New("변경 기록의 자리를 읽지 못했습니다")
	}
	return r[0], nil
}

func position(ctx context.Context, c *mysum.Conn) (mylog.Pos, error) {
	r, err := status(ctx, c)
	if err != nil {
		return mylog.Pos{}, err
	}
	return mylog.ParsePos(r[0] + ":" + r[1])
}
