// Package pgsrc 는 운영 중인 PostgreSQL에 닿는 단 한 곳이다. 읽기와 이름표 남기기만 한다. 되살리기와 시험 프로그램은 이것을 가져다 쓸 수 없다(tools/check_paths).
package pgsrc

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/db/pgsum"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/proc"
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
	Bytes     int64
	SlotKeep  int64 // max_slot_wal_keep_size, MB. -1이면 끝없이 쌓인다
	Confs     map[string]string
}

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
var needed = []string{"max_connections", "max_worker_processes", "max_wal_senders", "max_prepared_transactions", "max_locks_per_transaction"}

func settings(ctx context.Context, c *pgsum.Conn) (map[string]string, error) {
	out := map[string]string{}
	rows, err := c.Rows(ctx, `select name, setting from pg_settings where name in ('`+strings.Join(needed, "','")+`')`)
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
	if v, e := c.One(ctx, `select coalesce(sum(pg_database_size(oid)),0)::text from pg_database where has_database_privilege(oid,'connect')`); e == nil {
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
		add("slot_no_limit", "노아가 오래 멈추면 운영 DB의 디스크에 변경 기록이 끝없이 쌓일 수 있습니다. 한도를 정해 두세요(DB 디스크 빈자리의 절반쯤)", "ALTER SYSTEM SET max_slot_wal_keep_size = '10GB'; SELECT pg_reload_conf();", false)
	}
	if get["full_page_writes"] == "off" || get["fsync"] == "off" {
		add("unsafe_settings", "fsync나 full_page_writes가 꺼져 있습니다. 서버가 갑자기 꺼지면 DB가 깨질 수 있는 설정입니다", "", false)
	}
	for _, p := range []string{"pg_basebackup", "pg_receivewal", "pg_verifybackup", "pg_waldump"} {
		v, e := s.version(ctx, p)
		if e != nil || v != in.Server.Major {
			add("programs", fmt.Sprintf("%s가 없거나 서버(%d)와 주 버전이 다릅니다", filepath.Join(s.BinDir, p), in.Server.Major), "", true)
			break
		}
	}
	return in, out, nil
}

func (s Source) version(ctx context.Context, program string) (int, error) {
	r, err := proc.Run(ctx, proc.Cmd{Path: filepath.Join(s.BinDir, program), Args: []string{"--version"}, Env: []string{"LC_ALL=C"}})
	if err != nil {
		return 0, err
	}
	f := strings.Fields(string(r.Stdout))
	if len(f) < 3 {
		return 0, errors.New("버전을 읽지 못했습니다")
	}
	n := f[2]
	if i := strings.IndexFunc(n, func(r rune) bool { return r < '0' || r > '9' }); i > 0 { // 18.7, 18beta1
		n = n[:i]
	}
	return strconv.Atoi(n)
}

// FindBins 는 이 컴퓨터에 깔린 PostgreSQL 프로그램 폴더 가운데 주 버전이 맞는 것이다.
func FindBins(ctx context.Context, major int) string {
	l, _ := filepath.Glob("/usr/lib/postgresql/*/bin")
	m, _ := filepath.Glob("/usr/pgsql-*/bin")
	l = append(append(l, m...), "/usr/local/pgsql/bin", "/usr/bin")
	slices.Reverse(l[:len(l)-2])
	for _, d := range l {
		if _, err := os.Stat(filepath.Join(d, "pg_receivewal")); err != nil {
			continue
		}
		if v, err := (Source{BinDir: d}).version(ctx, "pg_receivewal"); err == nil && (major == 0 || v == major) {
			return d
		}
	}
	return ""
}

func (s Source) env() []string {
	return []string{"LC_ALL=C", "TZ=UTC", "PATH=/usr/bin:/bin", "PGPASSWORD=" + s.Addr.Password, "PGAPPNAME=" + s.Slot, "PGCONNECT_TIMEOUT=15", "PGPASSFILE=/dev/null", "HOME=/nonexistent"}
}

func (s Source) at() []string {
	return []string{"--host=" + s.Addr.Host, "--port=" + strconv.Itoa(s.Addr.Port), "--username=" + s.Addr.User, "--no-password"}
}
