package core

import (
	"fmt"
	"strings"
	"time"
)

// KST 는 화면에 쓰는 시각이다. 기록에는 언제나 UTC로 적는다.
var KST = time.FixedZone("KST", 9*3600)

func Day(t time.Time) string   { t = t.In(KST); return fmt.Sprintf("%d월 %d일", t.Month(), t.Day()) }
func Stamp(t time.Time) string { return t.In(KST).Format("2006-01-02 15:04:05") }

// Span 은 걸린 시간을 쉬운 말로 쓴다. 내려 깎지 않는다: 7분 30초를 7분이라고 하지 않는다.
func Span(d time.Duration) string {
	d = max(d, 0)
	s := int64(d.Round(time.Second) / time.Second)
	switch {
	case s < 60:
		return fmt.Sprintf("%d초", s)
	case s < 3600 && s%60 == 0:
		return fmt.Sprintf("%d분", s/60)
	case s < 3600:
		return fmt.Sprintf("%d분 %d초", s/60, s%60)
	case s < 48*3600 && s/60%60 == 0:
		return fmt.Sprintf("%d시간", s/3600)
	case s < 48*3600:
		return fmt.Sprintf("%d시간 %d분", s/3600, s/60%60)
	}
	return fmt.Sprintf("%d일", s/86400)
}

func cellWord(c Cell) string {
	switch c.State {
	case Fail:
		return "실패"
	case Unknown:
		return "모름"
	case Partial:
		return "일부만"
	case Due:
		return "다시 볼 때"
	}
	w := fmt.Sprintf("%s 사본을 %s에 되살려 봤음. %s", Stamp(c.Proven.AsOf)[5:16], Day(c.Proven.TestedAt), Span(time.Duration(c.Proven.Seconds*float64(time.Second))))
	if c.Untested > 0 {
		w += fmt.Sprintf(" · 새 사본 %d개는 아직 되살려 보지 않음", c.Untested)
	}
	return w
}

var problemWords = map[string]string{
	ProbUnreadable:    "읽지 못한 파일",
	ProbChanging:      "백업 도중에 바뀐 파일",
	ProbSpecial:       "소켓이나 장치라 백업할 내용이 없는 파일",
	ProbBadName:       "이름의 글자가 깨져 있어 그대로 되살릴 수 없는 파일",
	ProbSkippedDB:     "켜진 DB의 폴더라 뺀 것",
	ProbSilentChange:  "크기와 시각은 그대로인데 내용이 바뀐 파일",
	ProbMustMissing:   "꼭 있어야 하는데 없거나 빈 것",
	ProbUnreachable:   "저장소에 닿지 않음",
	ProbSourceChanged: "사무실 저장소의 자료 조각이 처음과 달라져 복사를 멈춤",
	ProbSourceMissing: "사무실 저장소의 자료 조각이 사라짐",
	ProbNoIsolation:   "시험 칸을 떼어 놓지 못함",
	ProbNoSpace:       "빈자리가 모자람",
	ProbLogBroken:     "변경 기록이 끊김",
	ProbNoMark:        "비교할 수 있는 기준점을 얻지 못함",
	ProbDBNotReady:    "DB에 연결하지 못했거나 백업할 준비가 안 됨",
	"other_server":    "주소는 같은데 전과 다른 DB 서버임",
	"new_tablespace":  "새 표 공간이 생겨 전체를 다시 떠야 함",
	"db_not_started":  "되살린 DB가 켜지지 않음",
	"db_unsafe":       "안전하게 되살릴 수 없는 DB",
	ProbNotReached:    "부탁한 지점까지 되살아나지 않음",
	ProbStatement:     "줄이 아니라 명령으로 적힌 변경이 있어(STATEMENT, DEFAULT (uuid()) 같은 것), 다시 돌린 결과가 원본과 같다고 할 수 없음",
	ProbClockMixed:    "되돌린 시각의 앞뒤에 시각과 순서가 뒤섞였거나 언제 끝났는지 모르는 작업이 있어, 그 시각의 모습이라고 할 수 없음",
	ProbTampered:      "누가 다른 장소의 조각을 건드림",
	"wrong_password":  "자료 암호가 틀림",
	"denied":          "열쇠에 권한이 없음",
	"full":            "저장소가 가득 참",
	"corrupt":         "보관한 자료가 깨짐",
	"no_repo":         "저장소를 찾지 못함",
	"conflict":        "다른 장소의 조각과 서로 다름. 보관하는 곳을 옮겼다면 다른 장소의 앞이름(prefix)을 새것으로 다시 정하고, 옮긴 적이 없다면 누가 다른 장소를 건드린 것일 수 있음",
	"mismatch":        "원본과 내용이 다름",
	"did_not_start":   "DB가 켜지지 않음",
	"db_unreachable":  "DB에 연결하지 못함",
	"db_version":      "DB와 도구의 버전이 다름",
	"tablespace":      "따로 둔 표 공간이 있어 시험하지 못함",
	"engine_changed":  "엔진 파일이 정해 둔 것과 다름",
	"unknown":         "까닭을 나누지 못한 오류",
	"wal_level":       "DB의 변경 기록 설정이 모자람",
	"slot_lost":       "변경 기록이 끊겨 전체를 다시 떠야 함",
	"cleanup":         "시험 폴더를 지우지 못함",
	"root_is_link":    "지킬 폴더가 링크로 바뀜",
}

// ProblemText 는 문제들을 한 줄로 쓴다.
func ProblemText(ps []Problem) string {
	var out []string
	for _, p := range ps {
		w, ok := problemWords[p.Code]
		if !ok {
			w = problemWords["unknown"] + "(" + p.Code + ")"
		}
		if p.Count > 0 {
			w += fmt.Sprintf(" %d개", p.Count)
		}
		out = append(out, w)
	}
	if len(out) == 0 {
		return "까닭이 적혀 있지 않습니다"
	}
	return strings.Join(out, ", ")
}

func first(ps []Problem, or string) string {
	if len(ps) > 0 {
		return ps[0].Code
	}
	return or
}

func sample(ps []Problem) (out []string) {
	for _, p := range ps {
		out = append(out, p.Sample...)
	}
	return
}

func names(d Drill) []string {
	if d.Files != nil {
		return d.Files.Names
	}
	if d.DB != nil {
		return d.DB.Names
	}
	return nil
}

func drillFailText(d Drill) string {
	if len(d.Problems) == 0 && d.Result == ResMismatch {
		return problemWords["mismatch"]
	}
	return ProblemText(d.Problems)
}
