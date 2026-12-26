package app

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"math/big"
	"os"
	"strings"
	"time"

	"rsc.io/qr"

	_ "embed"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/paper"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/third_party"
)

//go:embed paper.html
var paperHTML string

var paperPage = template.Must(template.New("paper").Funcs(template.FuncMap{
	"stamp": core.Stamp,
	"four":  func(s string) string { return strings.Join(chunks(s, 4), " ") },
	"add":   func(a, b int) int { return a + b },
	"sh":    func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }, // 종이의 명령을 그대로 쳐도 이름 속의 글자가 명령이 되지 않게
	"last":  func(g []string) string { return g[len(g)-1] },
	"front": func(g []string) []string { return g[:len(g)-1] },
}).Parse(paperHTML))

func chunks(s string, n int) (out []string) {
	for ; len(s) > n; s = s[n:] {
		out = append(out, s[:n])
	}
	return append(out, s)
}

// MakePaper 는 복구 종이 한 장을 만든다. 새 종이를 만들면 전의 확인은 효력이 없다.
// 종이에는 비밀이 들어 있으므로 부른 사람에게 바로 주고, 이 컴퓨터에 저장하지 않는다.
func (a *App) MakePaper(store string) (html string, p paper.Paper, err error) {
	t := a.Target()
	var s core.Store
	if store == "" { // 다른 장소가 있으면 그쪽의 종이다. 사무실이 사라졌을 때 쓸 것이기 때문이다
		for _, o := range t.Stores {
			if o.Place == core.PlaceFar {
				store = o.ID
			}
		}
	}
	if s, err = a.store(store); err != nil {
		return
	}
	sec, err := a.secrets(s)
	if err != nil {
		return
	}
	pin := third_party.PinnedEngine()
	p = paper.Paper{Format: core.FormatPaper, ID: core.NewID("p"), Name: t.Name, Target: t.ID, Made: a.now().UTC().Truncate(time.Second), Store: paper.PlaceOf(s),
		Password: sec.Password.Reveal(), Engine: paper.Engine{Name: pin.Name, Version: pin.Version, URL: pin.File.URL, Archive: pin.File.ArchiveSHA256, SHA256: pin.File.SHA256}}
	if s.Kind == "s3" {
		p.AccessKey, p.SecretKey = sec.AccessKey, sec.SecretKey.Reveal()
		if k, err := a.plat.LoadSecret(s.ID + ".recovery.access"); err == nil { // 종이에는 읽기만 되는 열쇠를 적는다
			v, err := a.plat.LoadSecret(s.ID + ".recovery.secret")
			if err != nil {
				return "", p, err
			}
			p.AccessKey, p.SecretKey = string(k), string(v)
		}
	}
	for _, it := range t.Items {
		p.Items = append(p.Items, paper.Item{ID: it.ID, Name: it.Label(), Kind: it.Kind, Rank: it.Rank})
	}
	code, err := qr.Encode(string(p.JSON()), qr.M)
	if err != nil {
		return "", p, err
	}
	var b strings.Builder
	err = paperPage.Execute(&b, map[string]any{"P": p, "Lines": paper.Lines(p.Password), "QR": template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(code.PNG())),
		"Version": Version})
	if err != nil {
		return "", p, err
	}
	return b.String(), p, a.change(func(t *core.Target) error { t.PaperID = p.ID; return nil })
}

// AskPaper 는 종이에서 보고 칠 묶음 둘을 고른다.
func (a *App) AskPaper() (x [2]int, err error) {
	id := a.Target().PaperID
	if id == "" {
		return x, errors.New("복구 종이를 먼저 만드세요")
	}
	n, err := rand.Int(rand.Reader, big.NewInt(paper.Groups*(paper.Groups-1)))
	if err != nil {
		return x, err
	}
	i := int(n.Int64())
	x[0], x[1] = i/(paper.Groups-1), i%(paper.Groups-1)
	if x[1] >= x[0] {
		x[1]++
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.askTwo[id] = x
	return x, nil
}

// ConfirmPaper 는 종이의 두 묶음이 맞는지 본다. 한 번 틀리면 다른 묶음을 다시 묻는다.
func (a *App) ConfirmPaper(first, second string) error {
	t := a.Target()
	a.mu.Lock()
	x, ok := a.askTwo[t.PaperID]
	delete(a.askTwo, t.PaperID)
	a.mu.Unlock()
	if !ok {
		return errors.New("먼저 물어볼 묶음을 받으세요")
	}
	p, err := a.plat.LoadSecret(passwordName)
	if err != nil {
		return err
	}
	norm := func(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
	if norm(first) != paper.Group(string(p), x[0]) || norm(second) != paper.Group(string(p), x[1]) {
		return errors.New("종이의 글자와 다릅니다. 새로 만든 종이가 맞는지 보고 다시 해 주세요")
	}
	c := core.Check{Target: t.ID, What: "paper", At: a.now(), Value: core.CheckValue{PaperID: t.PaperID, Confirmed: true}}
	return a.record(core.Evidence{Check: &c})
}

// OpenByPaper 는 이 컴퓨터에 저장된 암호를 쓰지 않고, 사람이 종이를 보고 친 값만으로 저장소를 열어 본다.
func (a *App) OpenByPaper(ctx context.Context, password, access, secret string) (n int, err error) {
	t := a.Target()
	if t.PaperID == "" {
		return 0, errors.New("복구 종이를 먼저 만드세요")
	}
	pw, err := paper.Read(password)
	if err != nil {
		return 0, err
	}
	s, err := a.store("")
	for _, o := range t.Stores {
		if o.Place == core.PlaceFar {
			s, err = o, nil
		}
	}
	if err != nil {
		return 0, err
	}
	x, err := a.eng.Open(ctx, repoOf(s), engine.Secrets{Password: engine.NewSecret(pw), AccessKey: strings.TrimSpace(access), SecretKey: engine.NewSecret(strings.Join(strings.Fields(secret), ""))}, engine.OpenOpts{ReadOnly: true})
	if err != nil {
		return 0, err
	}
	defer x.Close()
	all, err := x.List(ctx)
	if err != nil {
		return 0, err
	}
	for _, q := range all {
		if q.Tags["kind"] != "records" {
			n++
		}
	}
	if n == 0 {
		return 0, errors.New("열렸지만 되살릴 사본이 없습니다. 먼저 백업하세요")
	}
	c := core.Check{Target: t.ID, Store: "", What: "paper", At: a.now(), Value: core.CheckValue{PaperID: t.PaperID, Opened: true, Confirmed: true}}
	return n, a.record(core.Evidence{Check: &c})
}

// Ack 는 "내가 한 일이 맞음"이다. 까닭을 적어야 하고, 기록에 남는다.
func (a *App) Ack(run, reason string) error {
	if reason = strings.TrimSpace(reason); reason == "" || len(reason) > 500 {
		return errors.New("무엇을 했는지 한 줄로 적어 주세요")
	}
	for _, e := range a.Evidence() {
		if e.Run != nil && e.Run.ID == run && e.Run.SuddenChange {
			u := os.Getenv("USER")
			c := core.Check{Target: a.Target().ID, What: "ack", At: a.now(), Value: core.CheckValue{Run: run, Reason: reason, By: u}}
			return a.record(core.Evidence{Check: &c})
		}
	}
	return fmt.Errorf("그런 기록이 없습니다")
}
