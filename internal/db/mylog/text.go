package mylog

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"io"
	"regexp"
	"strings"
)

// 글로 적힌 사건을 읽는 곳이다. 줄(ROW)로 적힌 기록에도 구조를 바꾸는 명령은 언제나 글로 적힌다.
// 다시 돌렸을 때 원본과 같다고 말할 수 있는 것을 정해 두고, 그 밖의 것은 모두 의심한다. 나쁜 것을 늘어놓으면 빠뜨린 것이 초록이 된다.

const noBackslash = 1 << 20 // sql_mode의 NO_BACKSLASH_ESCAPES

// query 는 글로 적힌 사건의 글이다. z는 MariaDB가 줄여서 적은 것이다. 읽지 못했으면 거짓이다.
func query(b []byte, z bool) (q string, back bool, ok bool) {
	if len(b) < 13 {
		return "", false, false
	}
	vars := int(binary.LittleEndian.Uint16(b[11:]))
	skip := 13 + vars + int(b[8]) + 1
	if skip > len(b) {
		return "", false, false
	}
	back = true
	for v := b[13 : 13+vars]; len(v) > 0; { // 앞의 둘만 본다. 0은 표시(4), 1은 sql_mode(8)다. 언제나 이 순서로 온다
		if v[0] == 0 && len(v) >= 5 {
			v = v[5:]
			continue
		}
		if v[0] == 1 && len(v) >= 9 {
			back = binary.LittleEndian.Uint64(v[1:])&noBackslash == 0
		}
		break
	}
	if b = b[skip:]; !z {
		return string(b), back, true
	}
	if len(b) < 2 || b[0]&0xf0 != 0x80 || len(b) < 1+int(b[0]&7) { // 위의 넉 자는 줄이는 법(zlib), 아래는 원래 길이를 적은 칸의 수다
		return "", back, false
	}
	r, err := zlib.NewReader(bytes.NewReader(b[1+int(b[0]&7):]))
	if err != nil {
		return "", back, false
	}
	defer r.Close()
	out, err := io.ReadAll(io.LimitReader(r, head))
	return string(out), back, err == nil && len(out) < head
}

// plain 은 글에서 뜻만 남긴다. 주석은 지우고, 따옴표 안은 비우고, 소문자로 바꾼다.
// /*! ... */ 안은 주석이 아니라 도는 명령이다. 끝이 맺히지 않았으면 거짓이다.
func plain(q string, back bool) (string, bool) {
	var o strings.Builder
	run := 0 // /*! 안의 깊이
	for i := 0; i < len(q); {
		c := q[i]
		rest := q[i:]
		switch {
		case strings.HasPrefix(rest, "/*!") || strings.HasPrefix(rest, "/*M!"):
			i += strings.IndexByte(rest, '!') + 1
			for i < len(q) && q[i] >= '0' && q[i] <= '9' {
				i++
			}
			run++
			o.WriteByte(' ')
		case run > 0 && strings.HasPrefix(rest, "*/"):
			run--
			i += 2
			o.WriteByte(' ')
		case strings.HasPrefix(rest, "/*"):
			n := strings.Index(rest[2:], "*/")
			if n < 0 {
				return o.String(), false
			}
			i += n + 4
			o.WriteByte(' ')
		case c == '#' || strings.HasPrefix(rest, "--") && (len(rest) == 2 || rest[2] <= ' '):
			n := strings.IndexByte(rest, '\n')
			if n < 0 {
				i = len(q)
			} else {
				i += n + 1
			}
			o.WriteByte(' ')
		case c == '\'' || c == '"' || c == '`':
			for i++; ; i++ {
				if i >= len(q) {
					return o.String(), false
				}
				if q[i] == '\\' && back && c != '`' {
					i++
				} else if q[i] == c {
					if i+1 < len(q) && q[i+1] == c {
						i++
						continue
					}
					break
				}
			}
			i++
			if c == '`' {
				o.WriteString(" x_ ")
			} else {
				o.WriteString("''")
			}
		default:
			if c >= 'A' && c <= 'Z' {
				c += 32
			}
			o.WriteByte(c)
			i++
		}
	}
	return strings.TrimSpace(o.String()), run == 0
}

var (
	safe   = regexp.MustCompile(`^(drop|rename|truncate|grant|revoke|analyze|optimize|repair|flush|check|savepoint|release|rollback|commit|xa|set\s+(password|default\s+role)|comment)\b`)
	object = regexp.MustCompile(`\b(table|view|procedure|function|trigger|event|database|schema|index|user|role|server|sequence|package|tablespace|undo|logfile|resource|spatial)\b`)
	filled = regexp.MustCompile(`\bselect\b|\bvalues\s*(row\b|\()|\btable\b.*\btable\b`)
	adding = regexp.MustCompile(`^[\s(]*add\b`)
	number = regexp.MustCompile(`\b(auto_increment|serial)\b\s*($|[^=\s])`)
	key    = regexp.MustCompile(`\b(primary|unique|key)\b`)
	during = regexp.MustCompile(`^set\s+statement\b.*?\bfor\s+`) // MariaDB: 이 명령 하나에만 거는 설정
	value  = regexp.MustCompile(`\bdefault\b\s*(.*)$`)
	fixed  = regexp.MustCompile(`^([+-]?[0-9.]|_?[a-z0-9]*\s*''|null\b|true\b|false\b)`)
	call   = regexp.MustCompile(`([a-z0-9_$]+)\s*\(`)
	drift  = regexp.MustCompile(`@|\b(current_user|session_user|system_user|next\s+value|nextval|current_role|sysdate)\b`)
	now    = regexp.MustCompile(`^(current_timestamp|now|localtime|localtimestamp|current_date|curdate|json_array|json_object|decimal|varchar|char|int|binary|varbinary|cast|concat)$`)
)

// doubtful 은 다시 돌린 결과가 원본과 같다고 말할 수 없는 글인지다. s는 plain을 거친 것이다.
func doubtful(s string) bool {
	s = during.ReplaceAllString(strings.ReplaceAll(s, "\n", " "), "")
	switch {
	case s == "" || safe.MatchString(s):
		return false
	case strings.HasPrefix(s, "create"):
		switch object.FindString(s) {
		case "":
			return true
		case "table": // 내용까지 채우는 CREATE TABLE ... SELECT. 줄로 적는 서버는 구조만 글로 적고 내용은 줄로 적는다
			return filled.MatchString(s)
		}
		return false
	case strings.HasPrefix(s, "alter"):
		if object.FindString(s) != "table" {
			return false
		}
		return grows(s)
	}
	return true
}

var alter = regexp.MustCompile(`^alter\s+(online\s+|ignore\s+)*table\s+(if\s+exists\s+)?\S+(\s*\.\s*\S+)?\s+((no)?wait\s*[0-9]*\s+)?`)

// grows 는 있던 줄에 새 값을 채워 넣는 ALTER TABLE 가운데, 채우는 값이 돌릴 때마다 다를 수 있는 것이다: DEFAULT (uuid()), 새 AUTO_INCREMENT.
// 겹치는 줄을 버리라는 것(IGNORE)도 어느 줄이 남을지 모른다. 있던 칸을 AUTO_INCREMENT로 바꾸는 것은 값이 그대로 남으므로 괜찮지만, 그 자리에서 열쇠(KEY)까지 붙이면 0이던 줄에 새 번호가 매겨질 수 있다.
func grows(s string) bool {
	if m := alter.FindString(s); strings.Contains(m, "ignore ") {
		return true
	}
	s = alter.ReplaceAllString(s, "")
	depth, from := 0, 0
	for i := 0; i <= len(s); i++ {
		if i < len(s) {
			switch s[i] {
			case '(':
				depth++
			case ')':
				depth--
			}
			if s[i] != ',' || depth > 0 {
				continue
			}
		}
		one := s[from:i]
		if number.MatchString(one) && key.MatchString(one) {
			return true
		}
		if adding.MatchString(one) {
			if number.MatchString(one) {
				return true
			}
			for rest := one; ; {
				m := value.FindStringSubmatchIndex(rest)
				if m == nil {
					break
				}
				rest = rest[m[2]:]
				if fixed.MatchString(rest) {
					continue
				}
				if drift.MatchString(rest) {
					return true
				}
				for _, c := range call.FindAllStringSubmatch(rest, -1) {
					if !now.MatchString(c[1]) {
						return true
					}
				}
			}
		}
		from = i + 1
	}
	return false
}
