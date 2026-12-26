package pgsum

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
)

// 줄마다 해시(SHA-256)를 내고, 앞 128비트를 64비트 둘로 나눠 저마다 더한다.
// 더하기라서 줄의 순서와 상관없고, 같은 줄이 두 번이면 두 번 더해진다. XOR는 같은 줄이 짝수 번이면 지워지므로 쓰지 않는다.
// 줄은 글이 아니라 DB의 이진 모양(record_send)으로 읽는다. 시간대나 날짜 모양의 설정이 달라도 값이 같다.
const (
	total = `count(*)::text||' '||coalesce(sum(('x'||encode(substring(h,1,8),'hex'))::bit(64)::bigint),0)::text||' '||coalesce(sum(('x'||encode(substring(h,9,8),'hex'))::bit(64)::bigint),0)::text`
	// q가 아니라 q.*라고 적는다. 표에 q라는 칸이 있으면 q는 줄이 아니라 그 칸이다: 나머지 칸이 달라도 같다고 하게 된다.
	bin = `sha256(record_send(q.*))`
	// 이진 모양이 없는 자료형이 든 표. q::text라고 쓰면 표의 주인이 만들어 둔 형 바꾸기(CREATE CAST) 함수가 우리 권한으로 돈다.
	txt = `sha256(textsend(textin(record_out(q.*))))`
	// 목록에는 DB가 때때로 혼자 고치는 칸이 있다. 고친 것이 되돌리기나 순간의 모습을 따르지 않으므로 뺀다.
	cat = `sha256(textsend((to_jsonb(q.*)-'{relpages,reltuples,relallvisible,relallfrozen,relfrozenxid,relminmxid,relhasindex,relhasrules,relhastriggers,relhassubclass,datfrozenxid,datminmxid}'::text[])::text))`
)

// catalogs 는 표의 구조, 함수, 권한, 계정이 든 목록이다. 통계와 의존 관계는 넣지 않는다.
var catalogs = strings.Fields(`pg_aggregate pg_am pg_amop pg_amproc pg_attrdef pg_attribute pg_auth_members pg_authid pg_cast pg_class pg_collation
 pg_constraint pg_conversion pg_database pg_db_role_setting pg_default_acl pg_description pg_enum pg_event_trigger pg_extension
 pg_foreign_data_wrapper pg_foreign_server pg_foreign_table pg_index pg_inherits pg_language pg_largeobject_metadata pg_namespace
 pg_opclass pg_operator pg_opfamily pg_parameter_acl pg_partitioned_table pg_policy pg_proc pg_publication pg_publication_namespace pg_publication_rel
 pg_range pg_rewrite pg_sequence pg_shdescription pg_statistic_ext pg_tablespace pg_transform pg_trigger
 pg_ts_config pg_ts_config_map pg_ts_dict pg_ts_parser pg_ts_template pg_type pg_user_mapping`)

type table struct {
	oid  uint64
	name string
	kind string // u: UNLOGGED, d: 읽을 권한 없음, e: 아직 채우지 않은 구체화된 뷰, "": 보통
}

// Fix 는 이 연결의 글 모양을 고정한다.
func Fix(ctx context.Context, c *Conn) error {
	if _, err := c.Rows(ctx, `select set_config(name,'0',false) from pg_settings where name in ('transaction_timeout','idle_session_timeout')`); err != nil { // 17부터 있는 것도 있다. 켜져 있으면 큰 표를 세다가 끊긴다
		return err
	}
	return c.Exec(ctx, `set session statement_timeout=0; set lock_timeout='1s'; set idle_in_transaction_session_timeout=0; set search_path='pg_catalog';
 set row_security=off; set timezone='UTC'; set datestyle='ISO, YMD'; set intervalstyle='postgres'; set extra_float_digits=3; set bytea_output='hex'; set lc_monetary='C'; set jit=off`)
}

// Begin 은 읽기 전용으로 작업을 연다. 순간은 아직 붙잡지 않았다: 다음 물음(Snapshot)이 붙잡는다.
func Begin(ctx context.Context, c *Conn) error {
	return c.Exec(ctx, `begin transaction isolation level repeatable read read only`)
}

// Snapshot 은 Begin 바로 뒤에 부르면 그 순간의 모습을 붙잡는다.
func Snapshot(ctx context.Context, c *Conn) (string, error) {
	return c.One(ctx, `select pg_current_snapshot()::text`)
}

// tables 는 사람이 넣은 자료가 든 표들이다. 나뉜 표는 나뉜 조각마다 하나다.
func tables(ctx context.Context, c *Conn) (out []table, err error) {
	rows, err := c.Rows(ctx, `select c.oid::text, n.nspname||'.'||c.relname, case when c.relpersistence='u' then 'u' when not c.relispopulated then 'e' when not has_table_privilege(c.oid,'select') then 'd' else '' end
 from pg_class c join pg_namespace n on n.oid=c.relnamespace
 where c.relkind in ('r','m') and c.relpersistence<>'t' and (n.nspname not in ('pg_catalog','information_schema') and n.nspname !~ '^pg_toast' or c.oid=2613 and exists(select 1 from pg_largeobject_metadata))
 order by 2`)
	for _, r := range rows {
		oid, e := strconv.ParseUint(r[0], 10, 32)
		if e != nil {
			return nil, e
		}
		out = append(out, table{oid, r[1], r[2]})
	}
	return
}

// Lock 은 셀 표에 읽기 잠금을 잡는다. 읽기와 쓰기는 막지 않고, 그사이 표를 비우거나 구조를 바꾸는 일만 기다리게 한다.
func Lock(ctx context.Context, c *Conn) error {
	return c.Exec(ctx, `do $$ declare r record; begin
 for r in select c.oid::regclass::text t, c.relkind k from pg_class c join pg_namespace n on n.oid=c.relnamespace where `+lockable+` order by c.oid
 loop if r.k='r' then execute 'lock table only '||r.t||' in access share mode'; else execute 'select 1 from '||r.t||' limit 0'; end if; end loop; end $$`)
}

const lockable = `c.relkind in ('r','m') and c.relispopulated and c.relpersistence='p' and n.nspname not in ('pg_catalog','information_schema') and n.nspname !~ '^pg_toast' and has_table_privilege(c.oid,'select')`

// Lockable 은 이 연결이 보는 표들의 번호다. 잠근 뒤에 새 표가 생기지 않았는지 견준다.
func Lockable(ctx context.Context, c *Conn) (string, error) {
	return c.One(ctx, `select coalesce(string_agg(c.oid::text, ',' order by c.oid),'') from pg_class c join pg_namespace n on n.oid=c.relnamespace where `+lockable)
}

func one(ctx context.Context, c *Conn, oid uint64, how string) (core.TableSum, error) {
	var s core.TableSum
	// 표의 이름을 글에 섞지 않는다. 번호로 찾아 DB가 스스로 따옴표를 친다
	err := c.Exec(ctx, fmt.Sprintf(`do $do$ declare r text; begin
 execute (select format('select %s from (select %s h from only %%s q offset 0) z', %d::regclass)) into r; perform set_config('drc.sum', r, true); end $do$`,
		strings.ReplaceAll(strings.ReplaceAll(total, "'", "''"), "%", "%%"), strings.ReplaceAll(how, "'", "''"), oid))
	if err != nil {
		return s, err
	}
	v, err := c.One(ctx, `select current_setting('drc.sum')`)
	if err != nil {
		return s, err
	}
	f := strings.Fields(v)
	if len(f) != 3 {
		return s, errors.New("센 값을 읽지 못했습니다")
	}
	s.A, s.B = f[1], f[2]
	s.Rows, err = strconv.ParseInt(f[0], 10, 64)
	return s, err
}

// Sum 은 Begin이 붙잡은 순간의 모든 표를 센다. volatile은 늘 바뀌는 표로 미리 정해 둔 것이다.
func Sum(ctx context.Context, c *Conn, db string, volatile []string, step func(name string)) (out core.DBSum, err error) {
	out.Name = db
	ts, err := tables(ctx, c)
	if err != nil {
		return
	}
	// 줄의 글자를 다른 글자표로 바꾸지 않게 한다. 바꾸지 못하는 글자가 하나 있으면 표 전체를 못 센다
	if err = c.Exec(ctx, `select set_config('client_encoding', current_setting('server_encoding'), false)`); err != nil {
		return
	}
	defer func() {
		if e := c.Exec(ctx, `set client_encoding='UTF8'`); err == nil {
			err = e
		}
	}()
	for _, k := range catalogs {
		oid, e := c.One(ctx, `select coalesce(to_regclass('pg_catalog.'||$1)::oid,0)::text`, k)
		if e != nil {
			return out, e
		}
		if oid == "0" {
			continue // 이 판의 PostgreSQL에는 없다
		}
		n, _ := strconv.ParseUint(oid, 10, 32)
		s, e := one(ctx, c, n, cat)
		if e != nil {
			return out, fmt.Errorf("%s: %w", k, e)
		}
		s.Name = k
		out.Schema = append(out.Schema, s)
	}
	for _, t := range ts {
		if step != nil {
			step(db + ": " + t.name)
		}
		s := core.TableSum{}
		switch {
		case slices.Contains(volatile, t.name) || slices.Contains(volatile, db+"."+t.name):
			s.Why = "volatile"
		case t.kind == "u":
			s.Why = "unlogged"
		case t.kind == "d":
			s.Why = "denied"
		case t.kind == "e": // 읽으려 하면 오류가 난다. 되살린 쪽도 비어 있어야 같다(구조의 목록에서 함께 본다)
			s.A, s.B = "0", "0"
		default:
			if s, err = count(ctx, c, t.oid); err != nil {
				return out, fmt.Errorf("%s: %w", t.name, err)
			}
		}
		s.Name = t.name
		out.Tables = append(out.Tables, s)
	}
	return
}

// count 는 표 하나를 센다.
func count(ctx context.Context, c *Conn, oid uint64) (core.TableSum, error) {
	if err := c.Exec(ctx, `savepoint drc`); err != nil {
		return core.TableSum{}, err
	}
	s, err := one(ctx, c, oid, bin)
	if State(err) == "42883" { // 이진 모양이 없는 자료형
		if err = c.Exec(ctx, `rollback to drc`); err == nil {
			s, err = one(ctx, c, oid, txt)
		}
	}
	if why := reason(State(err)); why != "" { // 표 하나를 못 센다고 나머지까지 버리지 않는다. 못 센 까닭과 함께 "비교 못 함"으로 남는다
		if err = c.Exec(ctx, `rollback to drc`); err == nil {
			s = core.TableSum{Why: why}
		}
	}
	if err == nil {
		err = c.Exec(ctx, `release drc`)
	}
	return s, err
}

// reason 은 표 하나에만 걸린 오류의 까닭이다. 연결이 끊기거나 DB에 자리가 없는 것처럼 표의 탓이 아니면 비어 있다.
func reason(state string) string {
	switch {
	case state == "42501": // 권한 없음. 줄마다 거는 권한(RLS)에 걸려도 여기다. 일부만 보고 센 척하지 않는다
		return "denied"
	case state == "55P03": // 누가 표나 색인을 통째로 붙잡고 있다
		return "locked"
	case len(state) != 5, slices.Contains([]string{"08", "25", "40", "53", "57"}, state[:2]):
		return ""
	}
	return "unreadable"
}

// Databases 는 접속할 수 있는 DB들이다. 본뜨는 틀(template)도 센다: 되살린 것이 같아야 하므로.
func Databases(ctx context.Context, c *Conn) (out []string, err error) {
	rows, err := c.Rows(ctx, `select datname from pg_database where datallowconn and datconnlimit<>-2 order by datname`)
	for _, r := range rows {
		out = append(out, r[0])
	}
	return
}

// Diff 는 되살린 것(b)을 원본의 기록(a)과 견준다.
func Diff(a, b core.DBSum, r *core.DBCompare) {
	name := func(n string) {
		if len(r.Names) < 20 {
			r.Names = append(r.Names, a.Name+"."+n)
		}
	}
	got := map[string]core.TableSum{}
	for _, t := range b.Tables {
		got[t.Name] = t
	}
	for _, t := range a.Tables {
		r.Tables++
		g, ok := got[t.Name]
		delete(got, t.Name)
		switch {
		case !ok:
			r.Mismatch++
			name(t.Name + " (없음)")
		case t.Why == "volatile":
			r.Volatile++
		case t.Why != "":
			r.Skipped++
			name(t.Name)
		case g.Why == "unreadable": // 원본에서는 읽혔다
			r.Mismatch++
			name(t.Name + " (되살린 것을 읽지 못함)")
		case g.Why != "": // 되살린 쪽에서 못 셌다
			r.Skipped++
			name(t.Name)
		case t.Rows == g.Rows && t.A == g.A && t.B == g.B:
			r.ContentEqual++
		default:
			r.Mismatch++
			name(fmt.Sprintf("%s (원본 %d건, 되살린 것 %d건)", t.Name, t.Rows, g.Rows))
		}
	}
	for n := range got { // 원본에 없던 표
		r.Tables++
		r.Mismatch++
		name(n + " (원본에 없음)")
	}
	have := map[string]core.TableSum{}
	for _, t := range b.Schema {
		have[t.Name] = t
	}
	for _, t := range a.Schema {
		if g := have[t.Name]; g != t {
			r.SchemaEqual = false
			name(t.Name)
		}
	}
	if len(a.Schema) == 0 || len(a.Schema) != len(b.Schema) {
		r.SchemaEqual = false
	}
}
