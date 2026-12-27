package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/app"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/local"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/report"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/rescue"
)

type exerciseArgs struct {
	at, since, dbAt, into, out string
	real, yes                  bool
}

func (c *client) exercise(ctx context.Context, pos []string, q exerciseArgs) error {
	arg := func(n int) string {
		if n < len(pos) {
			return pos[n]
		}
		return ""
	}
	var ok map[string]any
	var s app.State
	const off = "일꾼을 먼저 켜세요. 훈련은 켜져 있는 일꾼이 합니다: drc agent"
	if do := arg(0); c.own && do != "report" { // 종이의 값은 켜져 있는 일꾼의 메모리에만 있다. 이 명령이 잠깐 켠 것은 곧 꺼진다
		if do != "" {
			return errors.New(off)
		}
		fmt.Fprintln(out1, off)
	}
	switch arg(0) {
	case "":
	case "start":
		since, err := moment(q.since)
		if err != nil {
			return err
		}
		if err := c.post(ctx, "/api/exercise/start", map[string]any{"real": q.real, "since": since}, &ok); err != nil {
			return err
		}
	case "open":
		in := bufio.NewReader(os.Stdin)
		v := map[string]string{}
		if err := c.get(ctx, "/api/state", &s); err != nil {
			return err
		}
		ask1 := func(key, what string, secret bool) (err error) { v[key], err = ask(in, what, secret); return }
		err := errors.Join(ask1("id", "종이 번호의 끝 네 글자", false), ask1("p1", "자료 암호 1줄 (확인 글자까지)", true), ask1("p2", "자료 암호 2줄 (확인 글자까지)", true))
		if slices.ContainsFunc(s.Target.Stores, func(o core.Store) bool { return o.Place == core.PlaceFar }) {
			err = errors.Join(err, ask1("access", "열쇠 이름", false), ask1("secret", "열쇠 비밀값", true))
		}
		if err != nil {
			return err
		}
		if err := c.post(ctx, "/api/exercise/open", map[string]string{"id": v["id"], "password": v["p1"] + " " + v["p2"], "access": v["access"], "secret": v["secret"]}, &ok); err != nil {
			return err
		}
	case "choose":
		if err := c.get(ctx, "/api/state", &s); err != nil {
			return err
		}
		if s.Exercise == nil {
			return errors.New("지금 하고 있는 훈련이 없습니다")
		}
		at, e1 := moment(q.at)
		dbAt, e2 := moment(q.dbAt)
		if err := errors.Join(e1, e2); err != nil {
			return err
		}
		if q.at == "" { // 안 적으면 노아가 권한 때다. 저장소가 멀쩡하면 지금이다
			at = s.Exercise.Choice.At
		}
		var h struct{ Hash string }
		if err := c.post(ctx, "/api/exercise/choose", map[string]any{"at": at, "dbat": dbAt, "into": q.into}, &h); err != nil {
			return err
		}
		if err := c.get(ctx, "/api/state", &s); err != nil {
			return err
		}
		showExercise(s)
		if !q.yes {
			a, err := ask(bufio.NewReader(os.Stdin), "이대로 되살릴까요? 승인하려면 \"승인\"이라고 치세요", false)
			if err != nil {
				return err
			}
			if a != "승인" {
				return errors.New("승인하지 않았습니다")
			}
		}
		if err := c.post(ctx, "/api/exercise/approve", map[string]string{"hash": h.Hash}, &ok); err != nil {
			return err
		}
	case "done", "skip", "stuck", "retry":
		if err := c.post(ctx, "/api/exercise/step", map[string]string{"step": arg(1), "do": arg(0), "note": strings.Join(pos[min(2, len(pos)):], " ")}, &ok); err != nil {
			return err
		}
	case "stop":
		if err := c.post(ctx, "/api/exercise/stop", map[string]string{"note": strings.Join(pos[1:], " ")}, &ok); err != nil {
			return err
		}
	case "report":
		return c.exerciseReport(ctx, arg(1), q.out)
	default:
		return errors.New("start, open, choose, done, skip, stuck, retry, stop, report 가운데 하나를 적어 주세요")
	}
	if err := c.get(ctx, "/api/state", &s); err != nil {
		return err
	}
	if s.Exercise != nil {
		showExercise(s)
		return nil
	}
	return c.pastExercises(ctx)
}

func showExercise(s app.State) {
	e := s.Exercise
	kind := "훈련"
	if e.Real {
		kind = "진짜 재해"
	}
	fmt.Fprintf(out1, "\n%s · %s에 시작 (%s 지남) · 재해가 난 때 %s\n", kind, core.Stamp(e.Start), core.Span(s.Now.Sub(e.Start)), core.Stamp(e.Since))
	for i, p := range e.Plan.Steps {
		l := e.Steps[i]
		took := ""
		switch {
		case !l.End.IsZero():
			took = core.Span(l.End.Sub(l.Start))
		case !l.Start.IsZero():
			took = core.Span(s.Now.Sub(l.Start)) + "째"
		}
		if p.GoalMin > 0 {
			took += fmt.Sprintf(" (목표 %d분)", p.GoalMin)
		}
		fmt.Fprintf(out1, "  [%s] %s  %s  %s\n", map[string]string{"waiting": "    ", "doing": "지금", "done": "끝남", "failed": "실패", "skipped": "건너뜀"}[l.State], p.ID, p.Title, took)
		if l.Note != "" {
			fmt.Fprintln(out1, "         ", l.Note)
		}
	}
	for _, h := range e.Hints {
		at := "지금"
		if !h.At.IsZero() {
			at = core.Stamp(h.At)
		}
		fmt.Fprintf(out1, "  · %s: %s\n", at, h.Why)
	}
	if e.Store != "" {
		at := "지금 모습"
		if !e.Choice.At.IsZero() {
			at = core.Stamp(e.Choice.At) + "의 모습"
		}
		fmt.Fprintf(out1, "  저장소: %s을 %s으로 엽니다\n", e.Where, at)
		if e.Choice.Auto && e.Real {
			fmt.Fprintln(out1, "  되살릴 때 저장소의 가장 새 자료부터 다시 찾고, 되살아나지 않으면 앞선 모습도 찾아봅니다. 정말로 연 때는 보고서에 적습니다")
		} else if e.Choice.Auto && slices.ContainsFunc(e.Found, func(s core.Seen) bool { return !s.At.Equal(e.Best) }) {
			fmt.Fprintln(out1, "  항목마다 가장 새 자료가 보이는 때가 달라, 저마다 그때의 모습으로 엽니다")
		}
		if e.Choice.Into != "" {
			fmt.Fprintln(out1, "  되살릴 자리:", e.Choice.Into)
		}
		if !e.Choice.DBAt.IsZero() {
			fmt.Fprintln(out1, "  DB를 되돌릴 때:", core.Stamp(e.Choice.DBAt))
		}
	}
	for _, l := range e.Items {
		if l.Text == core.NotInPlan {
			fmt.Fprintf(out1, "  %s: 순서표에 없어서 되살리지 않습니다\n", l.Name)
		}
	}
	if e.Store != "" && !s.Opened {
		fmt.Fprintln(out1, "  노아가 다시 켜졌습니다. drc exercise open으로 종이의 값을 다시 넣으세요")
	}
}

func (c *client) pastExercises(ctx context.Context) error {
	var l []app.PastExercise
	if err := c.get(ctx, "/api/exercises", &l); err != nil {
		return err
	}
	if len(l) == 0 {
		fmt.Fprintln(out1, "아직 훈련한 적이 없습니다. drc exercise start로 시작하세요")
	}
	for _, e := range l[:min(len(l), 5)] {
		fmt.Fprintf(out1, "%s  %s  %s\n  %s\n", e.ID, core.Stamp(e.Start), report.Word(e.Result), e.Headline)
		if !e.Sealed && !e.End.IsZero() {
			fmt.Fprintln(out1, "  주의: 기록장에 적힌 것과 다릅니다. 뒤에 바뀐 기록입니다")
		}
	}
	return nil
}

func (c *client) exerciseReport(ctx context.Context, id, out string) error {
	if out == "" {
		return errors.New("--out 뒤에 새 파일 이름을 적어 주세요(.html이나 .csv)")
	}
	if id == "" {
		var l []app.PastExercise
		if err := c.get(ctx, "/api/exercises", &l); err != nil {
			return err
		}
		if len(l) == 0 {
			return errors.New("끝난 훈련이 없습니다")
		}
		id = l[0].ID
	}
	var r struct{ HTML, CSV string }
	if err := c.get(ctx, "/api/exercise/report?id="+url.QueryEscape(id), &r); err != nil {
		return err
	}
	text := r.HTML
	if strings.HasSuffix(strings.ToLower(out), ".csv") {
		text = r.CSV
	}
	if err := writeNew(out, []byte(text)); err != nil {
		return err
	}
	fmt.Fprintln(out1, "보고서를", out, "에 썼습니다")
	return nil
}

func writeNew(p string, b []byte) error {
	w, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("새 파일이어야 합니다: %w", err)
	}
	_, err = w.Write(b)
	return errors.Join(err, w.Close())
}

// rescueReport 는 새 컴퓨터에서 되살린 결과를 훈련과 같은 한 장으로 만든다. 순서표가 없으므로 단계는 없다.
func rescueReport(name string, o rescue.Options, rs []rescue.Result, start, since time.Time) ([]byte, error) {
	low := strings.ToLower(name)
	if !strings.HasSuffix(low, ".html") && !strings.HasSuffix(low, ".csv") {
		b, err := json.MarshalIndent(rs, "", " ")
		return append(b, '\n'), err
	}
	h := local.New("").Describe()
	repo := o.Paper.Store
	e := core.Exercise{Format: core.FormatExercise, ID: core.NewID("e"), Target: o.Paper.Target, Name: o.Paper.Name, Real: true, Start: start.UTC(), End: time.Now().UTC(), Since: since, By: os.Getenv("USER"),
		Machine: core.Machine{CPUs: h.CPUs, MemoryMB: h.MemoryMB, OS: h.OS, Link: "network"}, Place: core.PlaceOffice, Where: repo.Path, PaperID: o.Paper.ID, Choice: core.Choice{At: o.Before, DBAt: o.At}}
	if repo.Kind == "s3" {
		e.Place, e.Where = core.PlaceFar, core.Store{Kind: "s3", Endpoint: repo.Endpoint, Bucket: repo.Bucket, Prefix: repo.Prefix}.Where()
	}
	if repo.Kind != "s3" || repo.Insecure {
		e.Machine.Link = "same_machine"
	}
	for _, r := range rs {
		e.Items = append(e.Items, r.Log(core.From{Place: e.Place, Where: e.Where}, e.Machine))
		e.Plan.Steps = append(e.Plan.Steps, core.Step{Action: core.ActRestore, Item: r.Item})
	}
	for _, it := range o.Paper.Items { // 종이에 있는데 결과가 없는 것도 적는다. 빠지면 모두 된 것으로 읽힌다
		if !slices.ContainsFunc(rs, func(r rescue.Result) bool { return r.Item == it.ID }) {
			e.Items = append(e.Items, core.ItemLog{Item: it.ID, Name: it.Name, Text: "이번에 되살리지 않았습니다"})
		}
	}
	e.Result = e.Summary()
	e.Plan.Steps = nil
	if strings.HasSuffix(low, ".csv") {
		return []byte(report.CSV(e, "")), nil
	}
	s, err := report.HTML(e, app.Version, "")
	return []byte(s), err
}
