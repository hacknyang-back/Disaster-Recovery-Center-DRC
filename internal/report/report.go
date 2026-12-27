// Package report 는 훈련이나 재해 한 번을 한 장으로 보인다. 되살리지 못한 것과 견주지 못한 것도 똑같이 크게 적는다.
package report

import (
	_ "embed"
	"fmt"
	"html/template"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
)

//go:embed report.html
var page string

var tmpl = template.Must(template.New("report").Funcs(template.FuncMap{
	"stamp": func(t time.Time) string {
		if t.IsZero() {
			return "-"
		}
		return core.Stamp(t)
	},
	"span": span, "size": size, "num": num,
	"short": func(s string) string { return s[:min(len(s), 16)] },
}).Parse(page))

type row struct {
	core.StepLog
	Title, Who, Goal, Took, Word string
	Over                         bool
}

type item struct {
	core.ItemLog
	Word     string
	Six      [][2]string // 여섯 가지를 따로 보인다: 되살아난 것과 목표를 지킨 것은 다르다
	Skipped  []string    // 견주지 못한 것
	Declared bool        // 미리 정해 두고 견주지 않은 것이 있다
}

func span(sec float64) string {
	if sec > 0 && sec < 1 {
		return "1초 안"
	}
	return core.Span(time.Duration(sec * float64(time.Second)))
}

func size(n int64) string {
	f, u := float64(n), 0
	for ; f >= 1024 && u < 4; u++ {
		f /= 1024
	}
	if u > 0 && f < 10 {
		return fmt.Sprintf("%.1f %s", f, []string{"B", "KB", "MB", "GB", "TB"}[u])
	}
	return fmt.Sprintf("%.0f %s", f, []string{"B", "KB", "MB", "GB", "TB"}[u])
}

func num(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

var stateWord = map[string]string{"waiting": "시작 안 함", "doing": "하는 중", "done": "끝남", "failed": "실패", "skipped": "건너뜀"}
var resultWord = map[string]string{"": "하는 중", core.ResOK: "모두 되살아났고 모두 같음", core.ResPartial: "일부만", core.ResFailed: "되살리지 못함", core.ResInterrupted: "도중에 그만둠"}

// Word 는 결과 낱말을 사람의 말로 바꾼다.
func Word(result string) string { return resultWord[result] }

func rows(e core.Exercise) (out []row) {
	for i, s := range e.Plan.Steps {
		if i >= len(e.Steps) {
			break
		}
		l := e.Steps[i]
		r := row{StepLog: l, Title: s.Title, Who: map[string]string{"person": "사람", "drc": "노아"}[s.Who], Goal: "-", Took: "-", Word: stateWord[l.State]}
		if s.GoalMin > 0 {
			r.Goal = core.Span(time.Duration(s.GoalMin) * time.Minute)
		}
		if !l.Start.IsZero() && !l.End.IsZero() && l.State != "skipped" {
			d := l.End.Sub(l.Start)
			r.Took = span(d.Seconds())
			r.Over = s.GoalMin > 0 && d > time.Duration(s.GoalMin)*time.Minute
		}
		out = append(out, r)
	}
	return
}

func items(e core.Exercise) (out []item) {
	for _, l := range e.Items {
		x := item{ItemLog: l, Word: "되살리지 못함"}
		if d := l.Drill; d != nil {
			switch {
			case l.OK:
				x.Word = "되살아났고 같음"
			case d.Result == core.ResMismatch:
				x.Word = "원본과 다름"
			case !l.Ready.IsZero():
				x.Word = "일부만 견줌"
			}
			place := "가까운 곳"
			if d.From.Place == core.PlaceFar {
				place = "다른 장소"
			}
			x.Six = [][2]string{
				{"사본", fmt.Sprintf("%s · %s에 뜬 것까지 · 번호 %.12s", place, core.Stamp(d.From.AsOf), d.From.Snapshot)},
				{"견준 것", compared(*d)},
				{"잃은 시간", e.RPO(l).Text},
				{"자료가 되살아날 때까지", e.RTO(l).Text},
				{"기계가 한 일", fmt.Sprintf("받기 %s · 되살리기 %s · 비교하기 %s · 처음부터 끝까지 %s", span(d.Seconds.Fetch), span(d.Seconds.Start+d.Seconds.Replay), span(d.Seconds.Compare), span(d.Seconds.Total))},
				{"자료", data(*d)},
			}
			if !d.From.OpenedAt.IsZero() {
				x.Six[0][1] += " · 저장소를 " + core.Stamp(d.From.OpenedAt) + "의 모습으로 염"
			}
			if d.Isolation.Proved {
				x.Six = append(x.Six, [2]string{"떼어 놓기", "네트워크 없는 칸에서 했고, 원본과 노아의 설정을 못 읽는 것을 먼저 확인했습니다"})
			}
			x.Declared = d.Files != nil && d.Files.Volatile > 0 || d.DB != nil && d.DB.Volatile > 0 || len(d.Range.Exclude) > 0
			for _, r := range core.Truth(*d) {
				if e.Real && d.Result == core.ResFailed { // 견주지도 못했다. 수를 보고 하는 말은 모두 빈말이고, 까닭은 하나다
					x.Skipped = []string{l.Text}
					break
				}
				if e.Real && r.Code == core.ProbNoIsolation { // 진짜 복구는 시험 칸에서 하지 않는다
					continue
				}
				s := r.Text
				if len(r.Names) > 0 {
					s += ": " + strings.Join(r.Names[:min(len(r.Names), 10)], ", ")
					if n := len(r.Names) - 10; n > 0 {
						s += fmt.Sprintf(" 밖에 %d개", n)
					}
				}
				x.Skipped = append(x.Skipped, s)
			}
		}
		out = append(out, x)
	}
	return
}

// untilWhat 은 그 시간이 무엇까지인지다.
func untilWhat(e core.Exercise) string {
	if e.Result == core.ResInterrupted {
		return "재해부터 그만둘 때까지"
	}
	return "재해부터 모든 단계가 끝날 때까지"
}

// until 은 되살린 뒤에 사람이 확인한 시간까지 넣은 것이다. 자료가 되살아난 때가 목표 안이어도, 문을 다시 여는 것은 이때다.
func until(e core.Exercise) string {
	d := e.Until()
	if d <= 0 {
		return "모름"
	}
	s := core.Span(d)
	goal := 0
	for _, l := range e.Items {
		if g := l.Goal.RTOMin; g > 0 && (goal == 0 || g < goal) {
			goal = g
		}
	}
	if g := time.Duration(goal) * time.Minute; goal > 0 && d > g {
		s += fmt.Sprintf(". 가장 짧은 목표 %s보다 깁니다", core.Span(g))
	}
	return s
}

func compared(d core.Drill) string {
	switch {
	case d.DB != nil:
		return fmt.Sprintf("표 %d개 가운데 %d개, 줄 %s개의 내용", d.DB.Tables, d.DB.ContentEqual, num(d.Data.Rows))
	case d.Files != nil:
		return fmt.Sprintf("파일 %s개 가운데 %s개의 내용", num(d.Files.Total), num(d.Files.HashEqual))
	}
	return "없음"
}

func data(d core.Drill) string {
	s := size(d.Data.Bytes)
	if d.Data.Rows > 0 {
		s += ", 줄 " + num(d.Data.Rows) + "개"
	}
	if d.Data.Files > 0 {
		s += ", 파일 " + num(d.Data.Files) + "개"
	}
	return s
}

// left 는 순서표에 있는데 되살리지 않은 항목이다.
func left(e core.Exercise) (out []string) {
	for i, s := range e.Plan.Steps {
		if s.Action != core.ActRestore || i < len(e.Steps) && e.Steps[i].State != "skipped" && e.Steps[i].State != "waiting" {
			continue
		}
		out = append(out, s.Title)
	}
	for _, l := range e.Items {
		if l.Text == core.NotInPlan {
			out = append(out, l.Name+": "+l.Text)
		}
	}
	return
}

// HTML 은 인쇄하면 한 장이 되는 보고서다. note는 기록을 믿어도 되는지에 대한 말이다.
func HTML(e core.Exercise, version, note string) (string, error) {
	var b strings.Builder
	link := map[string]string{"same_machine": "이 컴퓨터 안의 저장소", "network": "네트워크 너머의 저장소"}[e.Machine.Link]
	if link == "" {
		link = "모름"
	}
	err := tmpl.Execute(&b, map[string]any{"E": e, "Head": e.Headline(), "Word": resultWord[e.Result], "Note": note, "UntilWhat": untilWhat(e), "Until": until(e), "Rows": rows(e), "Items": items(e), "Left": left(e), "Link": link, "Version": version})
	return shown(b.String()), err
}

// shown 은 글 방향을 뒤집는 글자와 제어 글자를 눈에 보이게 바꾼다. 이름은 남이 지었을 수 있다.
func shown(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' || unicode.Is(unicode.Bidi_Control, r) {
			fmt.Fprintf(&b, "‹%x›", r)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// CSV 는 표로 받는 것이다. 엑셀이 한글로 읽게 앞에 표시를 붙인다.
func CSV(e core.Exercise, note string) string {
	var b strings.Builder
	b.WriteString("\ufeff")
	put := func(cells ...string) {
		for i, c := range cells {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(safe(c))
		}
		b.WriteString("\r\n")
	}
	put("훈련 번호", e.ID, "종류", kind(e), "결과", resultWord[e.Result])
	put("재해가 난 때", stamp(e.Since), "시작", stamp(e.Start), "끝", stamp(e.End))
	put("한 줄", e.Headline())
	put(untilWhat(e), until(e))
	if note != "" {
		put("주의", note)
	}
	put()
	put("단계", "누가", "상태", "목표(분)", "걸린 초", "시작", "끝", "한 사람", "적은 것")
	for i, r := range rows(e) {
		sec, goal := "", ""
		if r.Took != "-" {
			sec = fmt.Sprintf("%.1f", r.End.Sub(r.Start).Seconds())
		}
		if g := e.Plan.Steps[i].GoalMin; g > 0 {
			goal = strconv.Itoa(g)
		}
		said := []string{r.Note}
		for _, s := range r.Stuck {
			said = append(said, "막힘 "+stamp(s.At)+" "+s.Why)
		}
		put(r.Title, r.Who, r.Word, goal, sec, stamp(r.Start), stamp(r.End), r.By, strings.TrimSpace(strings.Join(said, " / ")))
	}
	put()
	put("항목", "결과", "사본의 시각", "잃은 시간", "자료가 되살아날 때까지", "받기 초", "되살리기 초", "비교 초", "처음부터 끝까지 초", "바이트", "줄 수", "파일 수", "견준 것", "말")
	for _, x := range items(e) {
		d := core.Drill{}
		if x.Drill != nil {
			d = *x.Drill
		}
		f := func(v float64) string { return fmt.Sprintf("%.1f", v) }
		put(x.Name, x.Word, stamp(d.From.AsOf), e.RPO(x.ItemLog).Text, e.RTO(x.ItemLog).Text, f(d.Seconds.Fetch), f(d.Seconds.Start+d.Seconds.Replay), f(d.Seconds.Compare), f(d.Seconds.Total),
			strconv.FormatInt(d.Data.Bytes, 10), strconv.FormatInt(d.Data.Rows, 10), strconv.FormatInt(d.Data.Files, 10), compared(d), x.Text)
	}
	return shown(b.String())
}

func kind(e core.Exercise) string {
	if e.Real {
		return "진짜 재해"
	}
	return "훈련"
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return core.Stamp(t)
}

// safe 는 칸 하나다. 엑셀은 =, +, -, @로 시작하는 칸을 수식으로 돌린다. 한국어와 일본어 엑셀은 전각 글자도 그렇게 읽을 수 있다. 항목 이름은 남이 지었을 수 있다.
func safe(s string) string {
	if r, _ := utf8.DecodeRuneInString(s); s != "" && strings.ContainsRune("=+-@\t\r\n＝＋－＠", r) {
		s = "'" + s
	}
	if strings.ContainsAny(s, ",\"\r\n") {
		s = `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
	}
	return s
}
