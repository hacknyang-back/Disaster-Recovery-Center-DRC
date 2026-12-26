// Package pgsum 은 PostgreSQL의 표를 세는 방법이다. 원본과 되살린 것을 **똑같은 방법**으로 세야 하므로 여기 한 곳에만 둔다.
package pgsum

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// Addr 는 접속할 곳이다. Host가 /로 시작하면 소켓 폴더다.
type Addr struct {
	Host     string
	Port     int
	User     string
	Password string
	DB       string
}

// Local 은 이 컴퓨터 안의 DB인지다. 밖이면 암호화하지 않은 연결로는 접속하지 않는다.
func (a Addr) Local() bool {
	return strings.HasPrefix(a.Host, "/") || a.Host == "localhost" || a.Host == "127.0.0.1" || a.Host == "::1"
}

type Conn struct{ c *pgconn.PgConn }

// Dial 은 이 컴퓨터의 환경 변수나 .pgpass를 쓰지 않고, 준 것만으로 접속한다.
func Dial(ctx context.Context, a Addr) (*Conn, error) {
	q := func(s string) string { return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'" }
	mode, bind := "prefer", "prefer"
	if strings.HasPrefix(a.Host, "/") {
		mode = "disable"
	} else if !a.Local() {
		mode, bind = "require", "require" // 서버의 인증서와 비밀번호를 묶어 확인한다. 가운데서 가로채면 접속이 끝나지 않는다
	}
	cfg, err := pgconn.ParseConfig(fmt.Sprintf("host=%s port=%d user=%s password=%s dbname=%s sslmode=%s passfile=/dev/null servicefile=/dev/null connect_timeout=10 channel_binding=%s application_name=drc",
		q(a.Host), a.Port, q(a.User), q(a.Password), q(a.DB), mode, bind))
	if err != nil {
		return nil, errors.New("접속할 곳을 읽지 못했습니다") // 원문에는 비밀번호가 들어 있을 수 있다
	}
	cfg.Password = a.Password
	cfg.RuntimeParams = map[string]string{"application_name": "drc", "client_encoding": "UTF8", "search_path": "pg_catalog"} // DB의 주인이 정해 둔 search_path로 남의 함수를 부르지 않는다
	c, err := pgconn.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &Conn{c}, nil
}

func (c *Conn) Close() {
	ctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	_ = c.c.Close(ctx)
}

func (c *Conn) PID() uint32 { return c.c.PID() }

// Exec 는 값이 들어가지 않는, 우리가 적은 글만 받는다.
func (c *Conn) Exec(ctx context.Context, sql string) error {
	_, err := c.c.Exec(ctx, sql).ReadAll()
	return err
}

// Rows 의 값은 글에 섞지 않고 따로 보낸다.
func (c *Conn) Rows(ctx context.Context, sql string, args ...string) ([][]string, error) {
	var in [][]byte
	for _, a := range args {
		in = append(in, []byte(a))
	}
	r := c.c.ExecParams(ctx, sql, in, nil, nil, nil).Read()
	if r.Err != nil {
		return nil, r.Err
	}
	out := make([][]string, len(r.Rows))
	for i, row := range r.Rows {
		for _, v := range row {
			out[i] = append(out[i], string(v))
		}
	}
	return out, nil
}

// One 은 값 하나를 읽는다.
func (c *Conn) One(ctx context.Context, sql string, args ...string) (string, error) {
	r, err := c.Rows(ctx, sql, args...)
	if err != nil {
		return "", err
	}
	if len(r) != 1 || len(r[0]) == 0 {
		return "", fmt.Errorf("값 하나가 와야 하는데 %d줄이 왔습니다", len(r))
	}
	return r[0][0], nil
}

// State 는 PostgreSQL이 준 오류 번호다. 아니면 비어 있다.
func State(err error) string {
	var e *pgconn.PgError
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// LSN 은 변경 기록 안의 자리다.
type LSN uint64

func ParseLSN(s string) (LSN, error) {
	a, b, ok := strings.Cut(s, "/")
	hi, e1 := strconv.ParseUint(a, 16, 32)
	lo, e2 := strconv.ParseUint(b, 16, 32)
	if !ok || e1 != nil || e2 != nil {
		return 0, fmt.Errorf("변경 기록의 자리를 읽지 못했습니다: %.40q", s)
	}
	return LSN(hi<<32 | lo), nil
}

func (l LSN) String() string { return fmt.Sprintf("%X/%X", uint64(l)>>32, uint32(l)) }
