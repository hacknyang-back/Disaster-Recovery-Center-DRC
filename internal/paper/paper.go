// Package paper 는 복구 종이다. 컴퓨터와 관리 서버가 모두 사라졌을 때 이것과 다른 장소의 사본만으로 되살린다.
package paper

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
)

// abc 는 헷갈리는 글자(0 o 1 l i)를 뺀 31개다. 31은 소수라서 확인 글자가 한 글자 틀림과 두 글자 뒤바뀜을 모두 잡는다.
const abc = "23456789abcdefghjkmnpqrstuvwxyz"

const (
	lineLen  = 16
	lines    = 2
	groupLen = 4
)

var ErrTypo = errors.New("잘못 옮긴 글자가 있습니다")

// NewPassword 는 자료 암호를 만든다. 32글자, 약 158비트다.
func NewPassword() string {
	out := make([]byte, 0, lines*lineLen)
	for b := make([]byte, 1); len(out) < cap(out); {
		if _, err := rand.Read(b); err != nil {
			panic(err) // 무작위를 얻지 못하면 암호를 만들지 않는다
		}
		if int(b[0]) < 256/31*31 { // 앞쪽 글자가 더 자주 나오지 않게 한다
			out = append(out, abc[b[0]%31])
		}
	}
	return string(out)
}

func check(line string) byte {
	n := 0
	for i := range len(line) {
		n += (i + 1) * strings.IndexByte(abc, line[i])
	}
	return abc[n%31]
}

// Lines 는 종이에 적을 모양이다: 네 글자씩 네 묶음과 확인 글자.
func Lines(password string) (out [][]string) {
	for i := 0; i+lineLen <= len(password); i += lineLen {
		l := password[i : i+lineLen]
		var g []string
		for k := 0; k < lineLen; k += groupLen {
			g = append(g, l[k:k+groupLen])
		}
		out = append(out, append(g, string(check(l))))
	}
	return
}

// Read 는 사람이 종이를 보고 친 암호를 읽는다. 띄어쓰기와 대문자는 상관없다. 확인 글자가 있으면 맞는지 본다.
func Read(typed string) (string, error) {
	s := strings.Map(func(r rune) rune {
		if strings.ContainsRune(" \t\r\n-·.", r) {
			return -1
		}
		return r
	}, strings.ToLower(typed))
	for i := range len(s) {
		if strings.IndexByte(abc, s[i]) < 0 {
			return "", fmt.Errorf("%w: 종이에는 0, 1, i, l, o가 없습니다", ErrTypo)
		}
	}
	switch len(s) {
	case lines * lineLen:
		return s, nil
	case lines * (lineLen + 1):
		var out string
		for n := range lines {
			l := s[n*(lineLen+1) : (n+1)*(lineLen+1)]
			if check(l[:lineLen]) != l[lineLen] {
				return "", fmt.Errorf("%w: 자료 암호의 %d번째 줄을 다시 보세요", ErrTypo, n+1)
			}
			out += l[:lineLen]
		}
		return out, nil
	}
	return "", fmt.Errorf("%w: 글자 수가 맞지 않습니다(%d개)", ErrTypo, len(s))
}

// Group 은 확인할 때 물어볼 묶음 하나다. n은 0부터 센다.
func Group(password string, n int) string {
	if n < 0 || (n+1)*groupLen > len(password) {
		return ""
	}
	return password[n*groupLen : (n+1)*groupLen]
}

const Groups = lines * lineLen / groupLen

// Paper 는 종이에 적는 모든 것이다. QR에도 이대로 들어간다.
type Paper struct {
	Format    string    `json:"format"`
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Target    string    `json:"target"`
	Made      time.Time `json:"made"`
	Store     Place     `json:"store"`
	AccessKey string    `json:"access_key,omitempty"`
	SecretKey string    `json:"secret_key,omitempty"`
	Password  string    `json:"password"`
	Engine    Engine    `json:"engine"`
	Items     []Item    `json:"items"`
}

type Place struct {
	Kind     string `json:"kind" enum:"folder,s3"`
	Path     string `json:"path,omitempty"`
	Endpoint string `json:"endpoint,omitempty"`
	Bucket   string `json:"bucket,omitempty"`
	Prefix   string `json:"prefix,omitempty"`
	Region   string `json:"region,omitempty"`
	Insecure bool   `json:"insecure,omitempty"`
}

// Under 는 사람이 친 앞이름의 끝에 /를 붙인다. 빼고 치면 옆의 검사용 파일까지 우리 것으로 보거나, 있는 저장소를 없다고 한다.
func Under(prefix string) string {
	if prefix == "" || strings.HasSuffix(prefix, "/") {
		return prefix
	}
	return prefix + "/"
}

type Engine struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	URL     string `json:"url"`
	Archive string `json:"archive_sha256"`
	SHA256  string `json:"sha256"`
}

type Item struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Rank    int    `json:"rank"`
	Version string `json:"version,omitempty"` // DB의 버전
}

// PlaceOf 는 저장소의 자리를 종이에 적을 모양으로 바꾼다.
func PlaceOf(s core.Store) Place {
	return Place{s.Kind, s.Path, s.Endpoint, s.Bucket, s.Prefix, s.Region, s.Insecure}
}

func (p Place) Repo() engine.Repo {
	return engine.Repo{Path: p.Path, Endpoint: p.Endpoint, Bucket: p.Bucket, Prefix: p.Prefix, Region: p.Region, Insecure: p.Insecure}
}

func (p Paper) Secrets() engine.Secrets {
	return engine.Secrets{Password: engine.NewSecret(p.Password), AccessKey: p.AccessKey, SecretKey: engine.NewSecret(p.SecretKey)}
}

// Parse 는 QR에서 나온 글을 읽는다.
func Parse(data []byte) (p Paper, err error) {
	if err = core.Strict(data, core.FormatPaper, &p); err != nil {
		return
	}
	p.Password, err = Read(p.Password)
	return
}

func (p Paper) JSON() []byte { b, _ := json.Marshal(p); return b }
