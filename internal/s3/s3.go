// Package s3 는 S3 말을 쓰는 저장소에 노아가 직접 하는 일이다: 덮지 않고 올리기, 판 보기, 잠금 보기와 늘리기, 적합성 검사.
// 사본을 읽고 푸는 일은 엔진이 한다. 여기에는 자료를 지우는 길이 하나뿐이고(Delete), 적합성 검사의 시험 파일에만 쓴다.
package s3

import (
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
)

// 거절된 까닭. 이것을 섞으면 "권한이 없어서 못 지운 것"을 "잠겨서 못 지운 것"으로 센다.
var (
	ErrLocked   = errors.New("잠겨 있어 거절했습니다")
	ErrDenied   = fmt.Errorf("%w(S3)", engine.ErrDenied)
	ErrKey      = errors.New("열쇠가 틀렸습니다")
	ErrNotFound = errors.New("없습니다")
	ErrExists   = errors.New("이미 있습니다")
	ErrClock    = errors.New("이 컴퓨터의 시계가 저장소와 많이 다릅니다")
	ErrNoWay    = errors.New("이 저장소가 모르는 요청입니다")
)

// Error 는 저장소가 한 말이다. Code와 Status로 까닭을 가린다.
type Error struct {
	Status  int
	Code    string `json:"-"`
	Message string `json:"-"`
	Op      string
	kind    error
}

func (e *Error) Error() string {
	// 서버가 보낸 Code나 Message에는 요청의 열쇠가 그대로 들어 있을 수 있다.
	// 분류에만 쓰고 화면, 검사 기록과 오류 문자열에는 내보내지 않는다.
	return fmt.Sprintf("%v (%s, HTTP %d)", e.kind, e.Op, e.Status)
}
func (e *Error) Unwrap() error { return e.kind }

// Client 는 통 하나의 자리 하나만 본다. 이름은 모두 자리(Prefix) 아래의 상대 이름이다.
type Client struct {
	Repo   engine.Repo
	Access string
	Secret engine.Secret
	Limit  int64 // 올리기 속도. 초당 바이트. 0이면 끝없이
	pace   uploadPace
	skew   atomic.Int64 // 여러 갈래가 함께 쓴다
	http   *http.Client
}

func New(r engine.Repo, s engine.Secrets) *Client {
	return &Client{Repo: r, Access: s.AccessKey, Secret: s.SecretKey, http: &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, // 서명한 요청을 다른 주소로 보내지 않는다
		Transport: &http.Transport{DialContext: dial, TLSHandshakeTimeout: 15 * time.Second,
			ResponseHeaderTimeout: 2 * time.Minute, IdleConnTimeout: 30 * time.Second, MaxIdleConnsPerHost: 8},
	}}
}

// Skew 는 저장소의 시계가 이 컴퓨터보다 얼마나 앞서는지다. 마지막 답에서 읽었다.
func (c *Client) Skew() time.Duration { return time.Duration(c.skew.Load()) }

func (c *Client) Close() { c.http.CloseIdleConnections() }

const idle = 2 * time.Minute

// lively 는 이만큼 한 바이트도 오가지 않으면 끊는다. 멈춘 저장소를 끝없이 기다리면 뒤의 일이 모두 멈춘다.
type lively struct{ net.Conn }

func dial(ctx context.Context, network, addr string) (net.Conn, error) {
	c, err := (&net.Dialer{Timeout: 15 * time.Second}).DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	return lively{c}, nil
}

func (c lively) Read(p []byte) (int, error) {
	_ = c.SetReadDeadline(time.Now().Add(idle))
	return c.Conn.Read(p)
}

func (c lively) Write(p []byte) (int, error) {
	_ = c.SetDeadline(time.Now().Add(idle)) // 보내는 동안에는 답을 기다리는 쪽의 시간도 함께 늘린다
	return c.Conn.Write(p)
}

func hexsum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func mac(k []byte, s string) []byte {
	h := hmac.New(sha256.New, k)
	h.Write([]byte(s))
	return h.Sum(nil)
}

// escape 는 서명이 정한 대로 글자를 바꾼다. 표준 라이브러리의 것은 빈칸과 몇 글자가 다르다
func escape(s string, slash bool) string {
	var b strings.Builder
	for i := range len(s) {
		switch c := s[i]; {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_', c == '.', c == '~', c == '/' && !slash:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

type req struct {
	op, method, key string // key가 비면 통에 하는 일
	q               map[string]string
	h               map[string]string
	body            io.Reader
	size            int64
	sum             string // 몸의 SHA-256
}

// Sign 은 요청에 서명(AWS Signature V4)을 붙인다. sum은 몸의 SHA-256이다. 주소는 이미 escape를 거친 것이어야 한다.
func Sign(q *http.Request, region, access, secret, sum string, now time.Time) {
	if region == "" {
		region = "us-east-1"
	}
	day, at := now.Format("20060102"), now.Format("20060102T150405Z")
	q.Header.Set("x-amz-content-sha256", sum)
	q.Header.Set("x-amz-date", at)
	h := map[string]string{"host": q.URL.Host}
	for k := range q.Header {
		h[strings.ToLower(k)] = q.Header.Get(k)
	}
	var names []string
	for k := range h {
		names = append(names, k)
	}
	slices.Sort(names)
	var canon strings.Builder
	for _, k := range names {
		canon.WriteString(k + ":" + strings.TrimSpace(h[k]) + "\n")
	}
	signed, scope := strings.Join(names, ";"), day+"/"+region+"/s3/aws4_request"
	text := "AWS4-HMAC-SHA256\n" + at + "\n" + scope + "\n" + hexsum([]byte(strings.Join([]string{q.Method, q.URL.EscapedPath(), q.URL.RawQuery, canon.String(), signed, sum}, "\n")))
	key := mac(mac(mac(mac([]byte("AWS4"+secret), day), region), "s3"), "aws4_request")
	q.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+access+"/"+scope+", SignedHeaders="+signed+", Signature="+hex.EncodeToString(mac(key, text)))
}

func (c *Client) do(ctx context.Context, r req) (*http.Response, error) {
	path := "/" + escape(c.Repo.Bucket, true)
	if r.key != "" {
		path += "/" + escape(r.key, false)
	}
	var qs []string
	for k, v := range r.q {
		qs = append(qs, escape(k, true)+"="+escape(v, true))
	}
	slices.Sort(qs)
	scheme := "https://"
	if c.Repo.Insecure {
		scheme = "http://"
	}
	u, err := url.Parse(scheme + c.Repo.Endpoint + path)
	if err != nil {
		return nil, err
	}
	u.RawPath, u.RawQuery = path, strings.Join(qs, "&")
	if r.sum == "" {
		r.sum = hexsum(nil)
	}
	q, err := http.NewRequestWithContext(ctx, r.method, u.String(), r.body)
	if err != nil {
		return nil, err
	}
	q.URL = u
	q.ContentLength = r.size
	for k, v := range r.h {
		q.Header.Set(k, v)
	}
	now := time.Now().UTC()
	Sign(q, c.Repo.Region, c.Access, c.Secret.Reveal(), r.sum, now)
	res, err := c.http.Do(q)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// URL과 서명은 버리고 전송 계층의 원인은 남긴다. 연결 재설정과 권한 오류를 구분한다.
		if cause := errors.Unwrap(err); cause != nil {
			return nil, fmt.Errorf("%w (%s: %w)", engine.ErrUnreachable, r.op, cause)
		}
		return nil, engine.ErrUnreachable
	}
	monitorResponse(res)
	if d, err := http.ParseTime(res.Header.Get("Date")); err == nil {
		c.skew.Store(int64(d.Sub(now).Round(time.Second)))
	}
	if res.StatusCode/100 == 2 {
		return res, nil
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	var x struct{ Code, Message string }
	_ = xml.Unmarshal(b, &x)
	return nil, &Error{Status: res.StatusCode, Code: x.Code, Op: r.op, kind: kind(res.StatusCode, x.Code, x.Message)}
}

// 저장소마다 잠겨서 거절할 때 하는 말. "잠금 설정이 없다"거나 통의 이름에 worm이 든 것까지 잠금으로 세지 않는다.
var lockedWords = regexp.MustCompile(`(?i)protected by (?:an )?object lock|object is locked|object is worm protected|locked by (?:an )?object lock`)

// kind 는 거절된 까닭을 가린다. 잠겨서 거절했다는 말이 분명할 때만 잠금으로 센다. 모르면 "권한이 없음"이다.
func kind(status int, code, msg string) error {
	switch {
	case code == "InvalidAccessKeyId" || code == "SignatureDoesNotMatch" || code == "InvalidToken" || code == "ExpiredToken":
		return ErrKey
	case code == "RequestTimeTooSkewed":
		return ErrClock
	case code == "ObjectLocked" || (code == "AccessDenied" || code == "InvalidRequest") && lockedWords.MatchString(msg):
		return ErrLocked
	case status == http.StatusPreconditionFailed || code == "PreconditionFailed":
		return ErrExists
	case status == http.StatusNotImplemented || status == http.StatusMethodNotAllowed || code == "NotImplemented":
		return ErrNoWay
	case status == http.StatusNotFound:
		return ErrNotFound
	case status == http.StatusForbidden || status == http.StatusUnauthorized:
		return ErrDenied
	case status >= 500 || status == http.StatusTooManyRequests || code == "SlowDown":
		return engine.ErrUnreachable
	}
	return engine.ErrUnknown
}

// Put 은 없을 때만 올린다. 있으면 ErrExists다. 몸을 두 번 읽으므로 처음으로 되돌릴 수 있어야 한다.
// 저장소가 "없을 때만"을 모르면 ErrNoWay다. 덮을 수 있는 방법으로 바꿔 하지 않는다.
func (c *Client) Put(ctx context.Context, name string, body io.ReadSeeker) error {
	_, err := c.put(ctx, name, body, map[string]string{"if-none-match": "*"})
	return err
}

func (c *Client) put(ctx context.Context, name string, body io.ReadSeeker, h map[string]string) (version string, err error) {
	s, m := sha256.New(), md5.New()
	n, err := io.Copy(io.MultiWriter(s, m), body)
	if err != nil {
		return "", err
	}
	if _, err = body.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	h["content-md5"] = base64.StdEncoding.EncodeToString(m.Sum(nil)) // 잠긴 저장소에 올릴 때 꼭 있어야 한다. 도중에 깨진 것도 저장소가 거절한다
	res, err := c.do(ctx, req{op: "올리기", method: "PUT", key: c.Repo.Prefix + name, h: h, body: io.NopCloser(&slow{ctx: ctx, r: io.LimitReader(body, n), rate: c.Limit, pace: &c.pace}), size: n, sum: hex.EncodeToString(s.Sum(nil))})
	if err != nil {
		return "", err
	}
	return res.Header.Get("X-Amz-Version-Id"), drain(res)
}

func drain(r *http.Response) error {
	_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 1<<20))
	return r.Body.Close()
}

// uploadPace는 한 복사의 모든 PUT이 공유한다. 조각마다 처음 한 덩어리를
// 공짜로 보내거나, 한 갈래만 일할 때 한도의 1/4만 쓰는 것을 막는다.
type uploadPace struct {
	mu   sync.Mutex
	next time.Time
}

// slow 는 정한 속도보다 빨리 읽히지 않는다.
type slow struct {
	ctx  context.Context
	r    io.Reader
	rate int64
	pace *uploadPace
}

func (s *slow) Read(p []byte) (int, error) {
	if s.rate > 0 {
		p = p[:min(int64(len(p)), max(s.rate/10, 1))]
	}
	n, err := s.r.Read(p)
	if n == 0 || s.rate <= 0 {
		return n, err
	}
	q := s.pace
	q.mu.Lock()
	now := time.Now()
	// 운영체제의 타이머 오차까지만 따라잡는다. 오래 쉰 시간을 쌓아 두지 않는다.
	if q.next.Before(now.Add(-10 * time.Millisecond)) {
		q.next = now
	}
	q.next = q.next.Add(time.Duration(float64(n) / float64(s.rate) * float64(time.Second)))
	wait := time.Until(q.next)
	q.mu.Unlock()
	if wait > 0 {
		select {
		case <-time.After(wait):
		case <-s.ctx.Done():
			return 0, s.ctx.Err()
		}
	}
	return n, err
}

// Get 은 판 하나를 읽는다. version이 비면 가장 새 것. max보다 크면 오류다.
func (c *Client) Get(ctx context.Context, name, version string, max int64) ([]byte, error) {
	q := map[string]string{}
	if version != "" {
		q["versionId"] = version
	}
	res, err := c.do(ctx, req{op: "읽기", method: "GET", key: c.Repo.Prefix + name, q: q})
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, max+1))
	if err == nil && int64(len(b)) > max {
		err = fmt.Errorf("%s가 너무 큽니다", name)
	}
	return b, err
}

// Object 는 목록의 한 줄이다. 판 목록이면 Version이 있고, 숨김 표시면 Hidden이다.
type Object struct {
	Name    string // 자리를 뗀 이름
	Size    int64
	Mod     time.Time
	Version string
	Latest  bool
	Hidden  bool
	Tag     string // 내용이 같으면 같다. 회사마다 만드는 법이 다르므로 같은 저장소 안에서만 견준다
}

type listed struct {
	IsTruncated  bool
	EncodingType string
	NextContinuationToken,
	NextKeyMarker,
	NextVersionIdMarker string
	Contents, Version []entry
	DeleteMarker      []entry
}

type entry struct {
	Key          string
	Size         int64
	LastModified time.Time
	VersionId    string
	IsLatest     bool
	ETag         string
}

const maxObjects = 5_000_000 // 이보다 많으면 메모리가 모자란다

const maxPages = 100_000 // 끝나지 않는 목록에 붙잡히지 않는다. 한 장에 1000개

func (c *Client) pages(ctx context.Context, op string, q map[string]string, next func(l *listed) map[string]string, each func(Object) error) error {
	seen, n := "", 0
	for range maxPages {
		res, err := c.do(ctx, req{op: op, method: "GET", q: q})
		if err != nil {
			return err
		}
		var l listed
		err = xml.NewDecoder(io.LimitReader(res.Body, 64<<20)).Decode(&l)
		_ = res.Body.Close()
		if err != nil {
			return fmt.Errorf("%w (%s: 목록을 읽지 못함: %v)", engine.ErrUnknown, op, err)
		}
		if n += len(l.Contents) + len(l.Version) + len(l.DeleteMarker); n > maxObjects {
			return fmt.Errorf("%w (%s: 조각이 %d개를 넘습니다. 누가 쓰레기를 올렸을 수 있습니다)", engine.ErrUnknown, op, maxObjects)
		}
		plain := func(s string) string { return s }
		if l.EncodingType == "url" { // XML에 적을 수 없는 글자가 든 이름 하나로 목록 전체를 못 읽게 할 수 있다
			plain = func(s string) string {
				if p, err := url.QueryUnescape(s); err == nil {
					return p
				}
				return s
			}
		}
		l.NextKeyMarker = plain(l.NextKeyMarker)
		for i, part := range [][]entry{l.Contents, l.Version, l.DeleteMarker} {
			for _, e := range part {
				name, ok := strings.CutPrefix(plain(e.Key), c.Repo.Prefix)
				if !ok {
					return fmt.Errorf("%w (%s: 묻지 않은 자리의 이름을 줌)", engine.ErrUnknown, op)
				}
				if err := each(Object{name, e.Size, e.LastModified, e.VersionId, e.IsLatest, i == 2, e.ETag}); err != nil {
					return err
				}
			}
		}
		if !l.IsTruncated {
			return nil
		}
		more := next(&l)
		if k := fmt.Sprint(more); k == seen || len(more) == 0 {
			return fmt.Errorf("%w (%s: 목록이 이어지지 않음)", engine.ErrUnknown, op)
		} else {
			seen = k
		}
		for k, v := range more {
			q[k] = v
		}
	}
	return fmt.Errorf("%w (%s: 목록이 끝나지 않음)", engine.ErrUnknown, op)
}

// List 는 지금 보이는 것을 이름 순서로 준다.
func (c *Client) List(ctx context.Context, prefix string, each func(Object) error) error {
	return c.pages(ctx, "목록", map[string]string{"list-type": "2", "encoding-type": "url", "prefix": c.Repo.Prefix + prefix}, func(l *listed) map[string]string {
		if l.NextContinuationToken == "" {
			return nil
		}
		return map[string]string{"continuation-token": l.NextContinuationToken}
	}, each)
}

// Versions 는 지난 판과 숨김 표시까지 모두 준다.
func (c *Client) Versions(ctx context.Context, prefix string, each func(Object) error) error {
	return c.pages(ctx, "지난 판 목록", map[string]string{"versions": "", "encoding-type": "url", "prefix": c.Repo.Prefix + prefix}, func(l *listed) map[string]string {
		if l.NextKeyMarker == "" {
			return nil
		}
		return map[string]string{"key-marker": l.NextKeyMarker, "version-id-marker": l.NextVersionIdMarker}
	}, each)
}

// Lock 은 판 하나의 잠금이다. 없으면 Mode가 비어 있다.
type Lock struct {
	Mode  string    `xml:"Mode"`
	Until time.Time `xml:"RetainUntilDate"`
}

func (c *Client) Lock(ctx context.Context, name, version string) (l Lock, err error) {
	res, err := c.do(ctx, req{op: "잠금 보기", method: "GET", key: c.Repo.Prefix + name, q: map[string]string{"retention": "", "versionId": version}})
	if err != nil {
		var e *Error
		if errors.As(err, &e) && e.Code == "NoSuchObjectLockConfiguration" {
			return l, nil
		}
		return
	}
	defer res.Body.Close()
	return l, xml.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&l)
}

// Extend 는 잠금을 규정 준수 모드로 그날까지 늘린다. 줄이는 것은 저장소가 거절한다.
func (c *Client) Extend(ctx context.Context, name, version string, until time.Time) error {
	b := []byte(`<Retention xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Mode>COMPLIANCE</Mode><RetainUntilDate>` + until.UTC().Format("2006-01-02T15:04:05Z") + `</RetainUntilDate></Retention>`)
	m := md5.Sum(b)
	res, err := c.do(ctx, req{op: "잠금 늘리기", method: "PUT", key: c.Repo.Prefix + name, q: map[string]string{"retention": "", "versionId": version},
		h: map[string]string{"content-md5": base64.StdEncoding.EncodeToString(m[:])}, body: strings.NewReader(string(b)), size: int64(len(b)), sum: hexsum(b)})
	if err != nil {
		return err
	}
	return drain(res)
}

// Bucket 은 통의 설정이다.
type Bucket struct {
	Versioning bool
	Lock       bool
	Mode       string // 저절로 붙는 잠금
	Days       int
}

func (c *Client) Bucket(ctx context.Context) (b Bucket, err error) {
	res, err := c.do(ctx, req{op: "판 기록 설정 보기", method: "GET", q: map[string]string{"versioning": ""}})
	if err != nil {
		return
	}
	var v struct{ Status string }
	err = xml.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&v)
	_ = res.Body.Close()
	if err != nil && !errors.Is(err, io.EOF) {
		return
	}
	b.Versioning = v.Status == "Enabled"
	res, err = c.do(ctx, req{op: "잠금 설정 보기", method: "GET", q: map[string]string{"object-lock": ""}})
	if err != nil {
		if errors.Is(err, ErrNotFound) || errors.Is(err, ErrNoWay) {
			err = nil
		}
		return
	}
	defer res.Body.Close()
	var l struct {
		ObjectLockEnabled string
		Rule              struct {
			DefaultRetention struct {
				Mode        string
				Days, Years int
			}
		}
	}
	if err = xml.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&l); err != nil {
		return
	}
	d := l.Rule.DefaultRetention
	b.Lock, b.Mode, b.Days = l.ObjectLockEnabled == "Enabled", d.Mode, d.Days+365*d.Years
	return
}

// Delete 는 적합성 검사의 시험 파일에만 쓴다. 검사 자리가 아니면 하지 않는다. version이 비면 숨김 표시만 남는다.
func (c *Client) Delete(ctx context.Context, name, version string) error {
	if !strings.HasSuffix(c.Repo.Prefix, checkEnd) {
		return errors.New("시험 파일이 아닌 것은 지우지 않습니다")
	}
	q := map[string]string{}
	if version != "" {
		q["versionId"] = version
	}
	res, err := c.do(ctx, req{op: "지우기", method: "DELETE", key: c.Repo.Prefix + name, q: q})
	if err != nil {
		return err
	}
	return drain(res)
}

const checkEnd = "-check/" // 적합성 검사의 시험 파일이 놓이는 자리의 끝
