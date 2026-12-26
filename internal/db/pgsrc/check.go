// Package pgsrc 는 운영 중인 PostgreSQL에 닿는 단 한 곳이다. 읽기와 이름표 남기기만 한다. 되살리기와 시험 프로그램은 이것을 가져다 쓸 수 없다(tools/check_paths).
package pgsrc

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgroom"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgsum"
)

type Source struct {
	Addr   pgsum.Addr
	BinDir string // pg_basebackup이 있는 폴더. 서버와 주 버전이 같아야 한다
	Slot   string // 우리 것이라고 알아볼 이름
}

// Finding 은 연결을 확인하다가 알게 된 것이다. Stop이면 고치기 전에는 백업할 수 없다.
type Finding struct {
	Code string `json:"code"`
	Text string `json:"text"`
	Fix  string `json:"fix,omitempty"` // 관리자가 붙여 넣을 명령
	Stop bool   `json:"stop"`
}

type Info struct {
	Server    core.DBServer
	DataDir   string
	Databases []string
	Closed    []string // 접속을 막아 둔 DB. 사본에는 들어가지만 견줄 수 없다
	Bytes     int64
	SlotKeep  int64 // max_slot_wal_keep_size, MB. -1이면 끝없이 쌓인다
	Confs     map[string]string
}

// Of 는 항목에 적힌 DB에 붙는 길이다. 슬롯 이름은 항목의 번호로 정해지므로 남의 슬롯을 건드리지 않는다.
func Of(d core.DBConn, password, item string) Source {
	return Source{Addr: pgsum.Addr{Host: d.Host, Port: d.Port, User: d.User, Password: password}, BinDir: d.BinDir, Slot: "drc_" + strings.TrimPrefix(item, "i_")}
}

// SecretName 은 그 항목의 DB 비밀번호를 넣어 두는 이름이다.
func SecretName(item string) string { return "db_" + item }

// Account 는 관리자가 한 번 붙여 넣을 명령이다. 표를 고치는 권한은 없다.
func Account(password string, keepGB int64) string {
	s := `CREATE ROLE drc_backup LOGIN REPLICATION BYPASSRLS PASSWORD '` + strings.ReplaceAll(password, "'", "''") + `';
GRANT pg_read_all_data, pg_monitor TO drc_backup;
GRANT EXECUTE ON FUNCTION pg_create_restore_point(text) TO drc_backup;`
	if keepGB > 0 {
		s += fmt.Sprintf("\nALTER SYSTEM SET max_slot_wal_keep_size = '%dGB';\nSELECT pg_reload_conf();", keepGB)
	}
	return s
}

const home = "postgres" // 이름표를 남길 때 접속하는 DB

func (s Source) dial(ctx context.Context, db string) (*pgsum.Conn, error) {
	a := s.Addr
	a.DB = db
	return pgsum.Dial(ctx, a)
}

// 되살린 DB가 읽기 전용으로 켜지려면 원본보다 작으면 안 되는 설정이다.
var needed = []string{"max_connections", "max_worker_processes", "max_wal_senders", "max_prepared_transactions", "max_locks_per_transaction", "TimeZone"}

func settings(ctx context.Context, c *pgsum.Conn) (map[string]string, error) {
	out := map[string]string{}
	rows, err := c.Rows(ctx, `select name, reset_val from pg_settings where name in ('`+strings.Join(needed, "','")+`')`)
	for _, r := range rows {
		out[r[0]] = r[1]
	}
	return out, err
}

func spaces(ctx context.Context, c *pgsum.Conn) (out []string, err error) {
	rows, err := c.Rows(ctx, `select oid::text from pg_tablespace where spcname not in ('pg_default','pg_global') order by oid`)
	for _, r := range rows {
		out = append(out, r[0])
	}
	return
}

// Check 는 접속해서, 백업할 수 있는지와 무엇을 고쳐야 하는지를 본다. 아무것도 바꾸지 않는다.
func (s Source) Check(ctx context.Context) (in Info, out []Finding, err error) {
	c, err := s.dial(ctx, home)
	if err != nil {
		return in, nil, err
	}
	defer c.Close()
	add := func(code, text, fix string, stop bool) { out = append(out, Finding{code, text, fix, stop}) }
	get := map[string]string{}
	rows, err := c.Rows(ctx, `select name, coalesce(setting,'') from pg_settings where name in ('server_version','server_version_num','wal_level','max_slot_wal_keep_size','synchronous_standby_names',
 'data_directory','config_file','hba_file','ident_file','max_wal_senders','max_replication_slots','full_page_writes','fsync')`)
	if err != nil {
		return in, nil, err
	}
	for _, r := range rows {
		get[r[0]] = r[1]
	}
	num, _ := strconv.Atoi(get["server_version_num"])
	in.Server = core.DBServer{Kind: "postgres", Version: get["server_version"], Major: num / 10000}
	if in.Server.Major < 14 {
		add("old_version", "PostgreSQL 14부터 됩니다. 이 DB는 "+in.Server.Version+"입니다", "", true)
		return in, out, nil
	}
	if in.Server.Settings, err = settings(ctx, c); err != nil {
		return
	}
	if in.Server.Spaces, err = spaces(ctx, c); err != nil {
		return
	}
	if in.Server.System, err = c.One(ctx, `select system_identifier::text from pg_control_system()`); err != nil {
		return
	}
	if in.Server.Admin, err = c.One(ctx, `select rolname from pg_roles where oid=10`); err != nil {
		return
	}
	if in.Databases, err = pgsum.Databases(ctx, c); err != nil {
		return
	}
	// 글자 정렬이 달라질 수 있는 부품의 판을 서버에게 직접 묻는다. 주소가 이 컴퓨터여도 도커 안의 DB는 다른 것을 쓴다. 모르면 비워 두고, 되살린 뒤 색인을 하나씩 확인한다
	if in.Server.Libc, err = c.One(ctx, `select coalesce((select pg_collation_actual_version(oid) from pg_collation where collprovider='c' and pg_collation_actual_version(oid) is not null limit 1),'')`); err != nil {
		return
	}
	shut, err := c.Rows(ctx, `select datname, quote_ident(datname), datallowconn::text, (datconnlimit=-2)::text from pg_database where datname<>'template0' and (not datallowconn or datconnlimit=-2 or not has_database_privilege(oid,'connect')) order by 1`)
	if err != nil {
		return
	}
	if v, e := c.One(ctx, `select coalesce(sum(pg_database_size(oid)),0)::text from pg_database where datconnlimit<>-2 and has_database_privilege(oid,'connect')`); e == nil {
		in.Bytes, _ = strconv.ParseInt(v, 10, 64)
	}
	in.DataDir = get["data_directory"]
	in.Confs = map[string]string{"postgresql.conf": get["config_file"], "pg_hba.conf": get["hba_file"], "pg_ident.conf": get["ident_file"]}
	in.SlotKeep, _ = strconv.ParseInt(get["max_slot_wal_keep_size"], 10, 64)

	me, err := c.Rows(ctx, `select (rolsuper or rolreplication)::text, (rolsuper or pg_has_role(oid,'pg_read_all_data','usage'))::text, (rolsuper or rolbypassrls)::text,
 has_function_privilege('pg_create_restore_point(text)','execute')::text, (rolsuper or pg_has_role(oid,'pg_monitor','usage'))::text, rolsuper::text, pg_is_in_recovery()::text from pg_roles where rolname=current_user`)
	if err != nil || len(me) != 1 {
		return in, nil, errors.Join(err, errors.New("내 권한을 읽지 못했습니다"))
	}
	m := me[0]
	who := `"` + strings.ReplaceAll(s.Addr.User, `"`, `""`) + `"`
	for i, x := range []struct{ code, text, fix string }{
		{"no_replication", "통째로 뜰 권한이 없습니다", "ALTER ROLE " + who + " REPLICATION;"},
		{"no_read", "모든 표를 읽을 권한이 없습니다", "GRANT pg_read_all_data TO " + who + ";"},
		{"no_bypassrls", "줄마다 권한을 건 표가 있으면 일부만 보입니다", "ALTER ROLE " + who + " BYPASSRLS;"},
		{"no_restore_point", "변경 기록에 이름표를 남길 권한이 없습니다(postgres DB에서 치세요)", "GRANT EXECUTE ON FUNCTION pg_create_restore_point(text) TO " + who + ";"},
		{"no_monitor", "설정과 받기 상태를 볼 권한이 없습니다", "GRANT pg_monitor TO " + who + ";"},
	} {
		if m[i] != "true" {
			add(x.code, x.text, x.fix, true)
		}
	}
	for _, r := range shut {
		if r[3] == "true" {
			in.Closed = append(in.Closed, r[0])
			add("broken_db", "DB "+r[0]+"은(는) 지우다가 끊겨 쓸 수 없는 상태입니다. 그대로 두면 초록이 되지 않습니다", "DROP DATABASE "+r[1]+";", false)
		} else if r[2] == "true" {
			add("no_connect", "DB "+r[0]+"에 접속할 권한이 없습니다", "GRANT CONNECT ON DATABASE "+r[1]+" TO "+who+";", true)
		} else {
			in.Closed = append(in.Closed, r[0])
			add("closed_db", "접속을 막아 둔 DB "+r[0]+"은(는) 사본에는 들어가지만 내용을 견줄 수 없습니다. 그래서 초록이 되지 않습니다", "ALTER DATABASE "+r[1]+" WITH ALLOW_CONNECTIONS true;", false)
		}
	}
	if m[5] == "true" {
		add("superuser", "관리자 계정으로 접속했습니다. 되지만, 읽기만 하는 계정을 따로 만드는 것이 안전합니다", "", false)
	}
	if m[6] == "true" {
		add("standby", "복제본입니다. 원본(primary)에 연결하세요", "", true)
	}
	if l := get["wal_level"]; l != "replica" && l != "logical" {
		add("wal_level", "변경 기록이 모자랍니다. 고친 뒤 DB를 다시 켜야 합니다", "ALTER SYSTEM SET wal_level = 'replica';", true)
	}
	if n, _ := strconv.Atoi(get["max_wal_senders"]); n < 3 {
		add("max_wal_senders", "동시에 보낼 수 있는 수가 모자랍니다(3 이상). DB를 다시 켜야 합니다", "ALTER SYSTEM SET max_wal_senders = 10;", true)
	}
	if n, _ := strconv.Atoi(get["max_replication_slots"]); n < 2 {
		add("max_replication_slots", "복제 슬롯의 자리가 모자랍니다(2 이상). DB를 다시 켜야 합니다", "ALTER SYSTEM SET max_replication_slots = 10;", true)
	}
	if strings.Contains(get["synchronous_standby_names"], "*") {
		add("sync_all", "synchronous_standby_names에 *가 있습니다. 노아가 멈추면 운영의 쓰기가 함께 멈춥니다. 복제본의 이름을 하나씩 적으세요", "", true)
	}
	if in.SlotKeep < 0 {
		add("slot_no_limit", "노아가 오래 멈추면 운영 DB의 디스크에 변경 기록이 끝없이 쌓여 운영이 멈출 수 있습니다. 한도를 정해야 시작합니다. DB 디스크 빈자리의 절반보다 작게 정하세요. 빈자리가 20GB보다 적으면 아래의 10GB도 줄여야 합니다", "ALTER SYSTEM SET max_slot_wal_keep_size = '10GB'; SELECT pg_reload_conf();", true)
	}
	if in.SlotKeep >= 0 && in.SlotKeep < 1024 {
		add("slot_small", fmt.Sprintf("변경 기록을 붙들어 두는 한도가 %dMB입니다. 노아가 잠깐 멈추거나 쓰기가 몰리면 자주 끊깁니다", in.SlotKeep), "ALTER SYSTEM SET max_slot_wal_keep_size = '4GB'; SELECT pg_reload_conf();", false)
	}
	if get["full_page_writes"] == "off" || get["fsync"] == "off" {
		add("unsafe_settings", "fsync나 full_page_writes가 꺼져 있습니다. 서버가 갑자기 꺼지면 DB가 깨질 수 있는 설정입니다", "", false)
	}
	if l := s.extensions(ctx, in.Databases); len(l) > 0 {
		add("extensions", "확장을 쓰고 있습니다: "+strings.Join(l, ", ")+". 되살려 볼 이 컴퓨터와 나중에 되살릴 컴퓨터에도 같은 확장이 깔려 있어야 합니다", "", false)
	}
	for _, p := range []string{"pg_basebackup", "pg_receivewal", "pg_verifybackup", "pg_waldump"} {
		v, e := pgroom.Version(ctx, s.BinDir, p)
		if e != nil || v != in.Server.Major {
			text := fmt.Sprintf("%s가 없거나 서버(%d)와 주 버전이 다릅니다", filepath.Join(s.BinDir, p), in.Server.Major)
			if s.BinDir == "" {
				text = fmt.Sprintf("이 컴퓨터에서 PostgreSQL %d의 프로그램을 찾지 못했습니다. 깔려 있으면 프로그램 폴더(pg_basebackup이 든 폴더)를 적어 주세요. 없으면 서버와 같은 주 버전을 까세요", in.Server.Major)
			}
			add("programs", text, "", true)
			break
		}
	}
	return in, out, nil
}

// extensions 는 DB에 깔린 확장의 이름이다. 못 읽은 DB는 건너뛴다: 알려 주기만 하는 것이다.
func (s Source) extensions(ctx context.Context, dbs []string) (out []string) {
	for _, d := range dbs[:min(len(dbs), 20)] {
		c, err := s.dial(ctx, d)
		if err != nil {
			continue
		}
		rows, _ := c.Rows(ctx, `select extname from pg_extension where extname<>'plpgsql'`)
		c.Close()
		for _, r := range rows {
			if !slices.Contains(out, r[0]) {
				out = append(out, r[0])
			}
		}
	}
	slices.Sort(out)
	return
}

func (s Source) env() []string {
	tls := []string{}
	if !s.Addr.Local() { // 연결을 가로채는 쪽이 암호화를 거절해 비밀번호와 자료를 볼 수 없게 한다
		tls = []string{"PGSSLMODE=require", "PGCHANNELBINDING=require"}
	}
	return append(tls, "LC_ALL=C", "TZ=UTC", "PATH=/usr/bin:/bin", "PGPASSWORD="+s.Addr.Password, "PGAPPNAME="+s.Slot, "PGCONNECT_TIMEOUT=15", "PGPASSFILE=/dev/null", "HOME=/nonexistent")
}

func (s Source) at() []string {
	return []string{"--host=" + s.Addr.Host, "--port=" + strconv.Itoa(s.Addr.Port), "--username=" + s.Addr.User, "--no-password"}
}
