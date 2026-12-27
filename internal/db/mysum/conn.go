// Package mysum 은 MariaDB와 MySQL의 표를 세는 방법이다. 원본과 되살린 것을 **똑같은 방법**으로 세야 하므로 여기 한 곳에만 둔다.
package mysum

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

// Addr 는 접속할 곳이다. Host가 /로 시작하면 소켓 파일이나 그 폴더다.
type Addr struct {
	Host     string
	Port     int
	User     string
	Password string
}

// Local 은 이 컴퓨터 안의 DB인지다.
func (a Addr) Local() bool {
	return strings.HasPrefix(a.Host, "/") || a.Host == "localhost" || a.Host == "127.0.0.1" || a.Host == "::1"
}

// Socket 은 소켓 파일의 자리다. 주소로 붙으면 비어 있다.
func (a Addr) Socket() string {
	if !strings.HasPrefix(a.Host, "/") {
		return ""
	}
	if st, err := os.Stat(a.Host); err == nil && st.IsDir() {
		for _, n := range []string{"mysqld.sock", "mysql.sock"} {
			if _, err := os.Stat(filepath.Join(a.Host, n)); err == nil {
				return filepath.Join(a.Host, n)
			}
		}
		return filepath.Join(a.Host, "mysqld.sock")
	}
	return a.Host
}

// Conn 은 연결 하나다. 순간을 붙잡는 일은 연결에 묶이므로 여러 연결을 돌려쓰지 않는다.
type Conn struct {
	db    *sql.DB
	c     *sql.Conn
	id    uint64
	Maria bool
	Ver   string
}

// Dial 은 이 컴퓨터의 환경 변수나 설정 파일을 쓰지 않고, 준 것만으로 접속한다.
func Dial(ctx context.Context, a Addr) (*Conn, error) {
	cfg := mysql.NewConfig()
	cfg.User, cfg.Passwd = a.User, a.Password
	cfg.Net, cfg.Addr = "tcp", net.JoinHostPort(a.Host, strconv.Itoa(a.Port))
	if s := a.Socket(); s != "" {
		cfg.Net, cfg.Addr = "unix", s
	} else if !a.Local() { // 가운데서 가로채는 쪽을 가려낼 방법이 아직 없다. 비밀번호를 보내지 않는다
		return nil, errors.New("다른 컴퓨터의 MariaDB나 MySQL에는 접속하지 않습니다. DB가 있는 컴퓨터에 노아를 까세요")
	}
	cfg.Timeout, cfg.MaxAllowedPacket = 10*time.Second, 1<<30
	cfg.Logger = log.New(io.Discard, "", 0)
	cfg.CheckConnLiveness = false
	k, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, errors.New("접속할 곳을 읽지 못했습니다")
	}
	c := &Conn{db: sql.OpenDB(k)}
	c.db.SetMaxOpenConns(1)
	if c.c, err = c.db.Conn(ctx); err != nil {
		c.db.Close()
		return nil, err
	}
	var id string
	r, err := c.Rows(ctx, `select connection_id(), version()`)
	if err == nil && len(r) == 1 {
		id, c.Ver = r[0][0], r[0][1]
		c.id, err = strconv.ParseUint(id, 10, 64)
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	c.Maria = strings.Contains(c.Ver, "MariaDB")
	return c, nil
}

// Close 는 연결을 끊는다. 열려 있던 작업은 서버가 되돌린다.
func (c *Conn) Close() {
	if c.c != nil {
		_ = c.c.Close()
	}
	_ = c.db.Close()
}

func (c *Conn) ID() uint64 { return c.id }

func (c *Conn) Exec(ctx context.Context, q string) error {
	_, err := c.c.ExecContext(ctx, q)
	return err
}

// Rows 의 값은 글에 섞지 않고 따로 보낸다. 없는 값(NULL)은 빈 글자다.
func (c *Conn) Rows(ctx context.Context, q string, args ...any) (out [][]string, err error) {
	r, err := c.c.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	err = each(r, func(v []sql.RawBytes) {
		l := make([]string, len(v))
		for i, b := range v {
			l[i] = string(b)
		}
		out = append(out, l)
	})
	return out, err
}

func each(r *sql.Rows, fn func([]sql.RawBytes)) error {
	names, err := r.Columns()
	if err != nil {
		return err
	}
	v, p := make([]sql.RawBytes, len(names)), make([]any, len(names))
	for i := range v {
		p[i] = &v[i]
	}
	for r.Next() {
		if err := r.Scan(p...); err != nil {
			return err
		}
		fn(v)
	}
	return r.Err()
}

// One 은 값 하나를 읽는다.
func (c *Conn) One(ctx context.Context, q string, args ...any) (string, error) {
	r, err := c.Rows(ctx, q, args...)
	if err != nil {
		return "", err
	}
	if len(r) != 1 || len(r[0]) == 0 {
		return "", fmt.Errorf("값 하나가 와야 하는데 %d줄이 왔습니다", len(r))
	}
	return r[0][0], nil
}

// Vars 는 서버의 설정이다. 그 판에 없는 이름은 빠진다.
func (c *Conn) Vars(ctx context.Context, names ...string) (map[string]string, error) {
	q := `show global variables where variable_name in ('` + strings.Join(names, "','") + `')`
	rows, err := c.Rows(ctx, q)
	out := map[string]string{}
	for _, r := range rows {
		out[strings.ToLower(r[0])] = r[1]
	}
	return out, err
}

// Code 는 서버가 준 오류 번호다. 아니면 0이다.
func Code(err error) int {
	var e *mysql.MySQLError
	if errors.As(err, &e) {
		return int(e.Number)
	}
	return 0
}

// Quote 는 이름을 글에 넣을 수 있게 감싼다.
func Quote(s string) string { return "`" + strings.ReplaceAll(s, "`", "``") + "`" }

// Text 는 값을 글에 넣을 수 있게 감싼다. 준비된 물음으로 보낼 수 없는 명령에만 쓴다.
func Text(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `''`, "\x00", "").Replace(s) + "'"
}
