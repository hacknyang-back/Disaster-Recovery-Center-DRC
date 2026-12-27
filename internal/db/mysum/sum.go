package mysum

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
)

// Guest 로 시작하는 계정은 되살린 DB를 들여다보려고 시험 칸에서만 잠깐 만드는 것이다. 견주지 않는다.
const Guest = "drc_room_"

// Accounts 는 계정과 권한을 모아 견주는 자리의 이름이다.
const Accounts = "mysql"

// ErrMoved 는 세는 동안 표의 구조가 바뀐 것이다. 그 순간의 모습을 더는 읽을 수 없다. 다시 하면 된다.
var ErrMoved = errors.New("세는 동안 표의 구조가 바뀌었습니다")

var system = `('information_schema','performance_schema','sys','mysql')`

// sum 은 줄마다 해시(SHA-256)를 내고 앞 128비트를 64비트 둘로 나눠 저마다 더한 것이다. 줄의 순서와 상관없고, 같은 줄이 두 번이면 두 번 더해진다.
type sum struct {
	h    hash.Hash
	n    int64
	a, b uint64
}

func (s *sum) add(v []sql.RawBytes) {
	if s.h == nil {
		s.h = sha256.New()
	}
	s.h.Reset()
	var l [9]byte
	for _, x := range v { // 칸마다 길이를 앞에 둔다. 칸의 경계가 옮겨지거나 빈 글자와 없음(NULL)이 섞이면 달라진다
		if l[0] = 1; x == nil {
			l[0] = 0
		}
		binary.LittleEndian.PutUint64(l[1:], uint64(len(x)))
		s.h.Write(l[:])
		s.h.Write(x)
	}
	var d [sha256.Size]byte
	s.h.Sum(d[:0])
	s.n++
	s.a += binary.BigEndian.Uint64(d[:8])
	s.b += binary.BigEndian.Uint64(d[8:])
}

func (s *sum) as(name string) core.TableSum {
	return core.TableSum{Name: name, Rows: s.n, A: strconv.FormatUint(s.a, 10), B: strconv.FormatUint(s.b, 10)}
}

// Fix 는 이 연결의 글 모양을 고정한다. 글자는 다른 글자표로 바꾸지 않고 담긴 그대로 받는다.
func Fix(ctx context.Context, c *Conn) error {
	set := `set session sql_mode='', time_zone='+00:00', character_set_results=NULL, sql_quote_show_create=1, lock_wait_timeout=1, net_write_timeout=7200, net_read_timeout=7200, wait_timeout=28800, sql_select_limit=default, `
	if c.Maria {
		set += `max_statement_time=0, tx_isolation='REPEATABLE-READ'`
	} else {
		set += `max_execution_time=0, transaction_isolation='REPEATABLE-READ', show_gipk_in_create_table_and_information_schema=1, show_create_table_verbosity=0`
	}
	return c.Exec(ctx, set)
}

// Databases 는 사람이 만든 DB와, 계정이 든 자리다.
func Databases(ctx context.Context, c *Conn) (out []string, err error) {
	rows, err := c.Rows(ctx, `select schema_name from information_schema.schemata where schema_name not in `+system+` order by cast(schema_name as binary)`)
	for _, r := range rows {
		out = append(out, r[0])
	}
	return append(out, Accounts), err
}

type table struct {
	db, name, kind, engine string
}

func tables(ctx context.Context, c *Conn, db string) (out []table, err error) {
	rows, err := c.Rows(ctx, `select table_name, table_type, coalesce(engine,'') from information_schema.tables where table_schema=? and table_type not in ('VIEW','SYSTEM VIEW','TEMPORARY') order by cast(table_name as binary)`, db)
	for _, r := range rows {
		out = append(out, table{db, r[0], r[1], r[2]})
	}
	return
}

// each1 은 물음의 줄을 모두 하나의 합으로 만든다. 준비된 물음으로 보내야 실수(FLOAT)가 잘리지 않는다.
func (c *Conn) sum(ctx context.Context, name, q string, args ...any) (core.TableSum, error) {
	st, err := c.c.PrepareContext(ctx, q)
	if err != nil {
		return core.TableSum{}, err
	}
	defer st.Close()
	r, err := st.QueryContext(ctx, args...)
	if err != nil {
		return core.TableSum{}, err
	}
	defer r.Close()
	s := &sum{}
	if err := each(r, s.add); err != nil {
		return core.TableSum{}, err
	}
	return s.as(name), nil
}

// next 는 자동으로 매기는 번호의 다음 값이다. 취소한 작업이 쓴 번호는 변경 기록에 없어서 되살린 것과 다를 수 있다. 내용이 아니므로 뺀다.
var next = regexp.MustCompile(`(?m)^(\) ENGINE=\S+(?: [A-Z_]+=\S+)*?) AUTO_INCREMENT=[0-9]+`)

// Schema 는 DB 하나의 구조다: 표, 뷰, 함수, 트리거, 이벤트, DB의 설정. 하나하나 이름을 붙여 둔다.
func Schema(ctx context.Context, c *Conn, db string) (out []core.TableSum, err error) {
	text := func(name string, v ...string) {
		s, l := &sum{}, make([]sql.RawBytes, len(v))
		for i := range v {
			l[i] = append(sql.RawBytes{}, v[i]...)
		}
		s.add(l)
		out = append(out, s.as(name))
	}
	if db == Accounts {
		return accounts(ctx, c)
	}
	rows, err := c.Rows(ctx, `select default_character_set_name, default_collation_name from information_schema.schemata where schema_name=?`, db)
	if err != nil {
		return nil, err
	}
	if len(rows) != 1 {
		return nil, fmt.Errorf("%w: %s", ErrMoved, db)
	}
	text("(DB의 설정)", rows[0]...)
	ts, err := tables(ctx, c, db)
	if err != nil {
		return nil, err
	}
	show := func(what, name string) ([]string, error) {
		r, err := c.Rows(ctx, "show create "+what+" "+Quote(db)+"."+Quote(name))
		if n := Code(err); n == 1146 || n == 1305 || n == 1049 || n == 4091 {
			return nil, fmt.Errorf("%w: %s.%s", ErrMoved, db, name)
		}
		if err != nil {
			return nil, err
		}
		if len(r) != 1 || len(r[0]) < 2 {
			return nil, fmt.Errorf("%s의 구조를 읽지 못했습니다", name)
		}
		return r[0], nil
	}
	for _, t := range ts {
		what := "table"
		r, err := show(what, t.name)
		if err != nil {
			return nil, err
		}
		text("(구조) "+t.name, next.ReplaceAllString(r[1], "$1"))
	}
	for _, q := range []struct{ kind, sql string }{
		{"뷰", `select table_name, view_definition, check_option, definer, security_type, character_set_client, collation_connection from information_schema.views where table_schema=? order by 1`},
		{"트리거", `select trigger_name, event_manipulation, event_object_table, action_order, action_statement, action_timing, sql_mode, definer, character_set_client, collation_connection, database_collation from information_schema.triggers where trigger_schema=? order by 1`},
		{"이벤트", `select event_name, definer, time_zone, event_definition, event_type, execute_at, interval_value, interval_field, sql_mode, starts, ends, status, on_completion, event_comment from information_schema.events where event_schema=? order by 1`},
	} {
		rows, err := c.Rows(ctx, q.sql, db)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			text("("+q.kind+") "+r[0], r...)
		}
	}
	rows, err = c.Rows(ctx, `select routine_type, routine_name from information_schema.routines where routine_schema=? order by 1, 2`, db)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if !slices.Contains([]string{"PROCEDURE", "FUNCTION", "PACKAGE", "PACKAGE BODY"}, r[0]) {
			return nil, fmt.Errorf("모르는 것이 DB에 있습니다: %.40q", r[0])
		}
		d, err := show(strings.ToLower(r[0]), r[1])
		if err != nil {
			return nil, err
		}
		if len(d) < 3 || d[2] == "" {
			return nil, fmt.Errorf("함수 %s.%s의 내용을 볼 권한이 없습니다", db, r[1])
		}
		text("("+strings.ToLower(r[0])+") "+r[1], d...)
	}
	return out, nil
}

// accounts 는 계정과 권한의 목록이다. 비밀번호의 해시까지 견주되, 밖에는 합만 나간다.
func accounts(ctx context.Context, c *Conn) (out []core.TableSum, err error) {
	names := []string{"user", "db", "tables_priv", "columns_priv", "procs_priv", "proxies_priv", "role_edges", "default_roles", "global_grants", "func", "component", "servers"}
	if c.Maria {
		names = []string{"global_priv", "db", "tables_priv", "columns_priv", "procs_priv", "proxies_priv", "roles_mapping", "func", "servers"}
	}
	for _, n := range names {
		cols, err := c.Rows(ctx, `select column_name from information_schema.columns where table_schema='mysql' and table_name=? and data_type<>'timestamp' order by ordinal_position`, n)
		if err != nil {
			return nil, err
		}
		if len(cols) == 0 {
			continue
		}
		q, guest := "select ", ""
		for i, k := range cols {
			if i > 0 {
				q += ", "
			}
			q += Quote(k[0])
			if strings.EqualFold(k[0], "user") || strings.EqualFold(k[0], "to_user") {
				guest = " where " + Quote(k[0]) + " not like '" + strings.ReplaceAll(Guest, "_", `\_`) + "%'"
			}
		}
		s, err := c.sum(ctx, "(계정) "+n, q+" from mysql."+Quote(n)+guest)
		if err != nil {
			return nil, fmt.Errorf("mysql.%s: %w", n, err)
		}
		out = append(out, s)
	}
	return out, nil
}

// Sum 은 이 연결이 붙잡고 있는 순간의 DB 하나를 센다. volatile은 늘 바뀌는 표로 미리 정해 둔 것이다.
// 구조는 순간을 붙잡지 못하므로 여기서 세지 않는다. 부르는 쪽이 앞뒤로 두 번 읽어 견준다.
func Sum(ctx context.Context, c *Conn, db string, volatile []string, step func(db, name string)) (out []core.TableSum, err error) {
	if db == Accounts {
		return nil, nil
	}
	ts, err := tables(ctx, c, db)
	if err != nil {
		return nil, err
	}
	for _, t := range ts {
		if step != nil {
			step(db, t.name)
		}
		s := core.TableSum{Name: t.name}
		switch {
		case slices.Contains(volatile, t.name) || slices.Contains(volatile, db+"."+t.name):
			s.Why = "volatile"
		case !strings.EqualFold(t.engine, "InnoDB"): // 한 순간의 모습을 붙잡을 수 없고, 갑자기 꺼지면 변경 기록과 어긋난다
			s.Why = "not_innodb"
		default:
			if s, err = count(ctx, c, t); err != nil {
				return nil, fmt.Errorf("%s.%s: %w", db, t.name, err)
			}
			s.Name = t.name
		}
		out = append(out, s)
	}
	return out, nil
}

// count 는 표 하나를 센다. 세고 나면 그 표를 놓아 준다. 놓지 않으면 구조를 바꾸려는 사람이 끝까지 기다린다.
func count(ctx context.Context, c *Conn, t table) (s core.TableSum, err error) {
	cols, err := c.Rows(ctx, `select column_name from information_schema.columns where table_schema=? and table_name=? order by ordinal_position`, t.db, t.name)
	if err != nil {
		return s, err
	}
	if len(cols) == 0 {
		return s, fmt.Errorf("%w: %s.%s", ErrMoved, t.db, t.name)
	}
	var l []string
	for _, k := range cols { // *라고 적으면 감춘 칸(INVISIBLE)이 빠진다
		l = append(l, Quote(k[0]))
	}
	q := "select " + strings.Join(l, ", ") + " from " + Quote(t.db) + "." + Quote(t.name)
	if t.kind == "SYSTEM VERSIONED" { // 지난 줄까지
		q += " for system_time all"
	}
	if err = c.Exec(ctx, `savepoint drc`); err != nil {
		return s, err
	}
	s, err = c.sum(ctx, t.name, q)
	if why := reason(Code(err)); why != "" { // 표 하나를 못 센다고 나머지까지 버리지 않는다. 못 센 까닭과 함께 "비교 못 함"으로 남는다
		s, err = core.TableSum{Why: why}, nil
	} else if moved(Code(err)) {
		return s, fmt.Errorf("%w: %v", ErrMoved, err)
	}
	if err == nil {
		err = c.Exec(ctx, `rollback to savepoint drc`)
	}
	return s, err
}

func moved(n int) bool { return slices.Contains([]int{1412, 1146, 1054, 1049, 1615}, n) }

// reason 은 표 하나에만 걸린 오류의 까닭이다. 연결이나 서버의 탓이면 비어 있다.
func reason(n int) string {
	switch {
	case n == 0 || moved(n) || slices.Contains([]int{1021, 1037, 1038, 1040, 1041, 1053, 1077, 1213, 1317, 1927, 1969, 3024, 4031}, n):
		return ""
	case n == 1142 || n == 1143 || n == 1044 || n == 1045 || n == 1227:
		return "denied"
	case n == 1205:
		return "locked"
	}
	return "unreadable"
}
