package report

import (
	"encoding/csv"
	"strings"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
)

func sample() core.Exercise {
	at := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	t := core.Target{Items: []core.Item{{ID: "i_db", Name: "주문 DB"}}}
	e := core.Exercise{ID: "e_1", Name: "가게", Since: at, Start: at, End: at.Add(time.Hour), Place: core.PlaceFar, Where: "s3:h/b/p", Plan: core.DefaultPlan(t)}
	for _, s := range e.Plan.Steps {
		e.Steps = append(e.Steps, core.StepLog{ID: s.ID, State: "done", Start: at, End: at.Add(7 * time.Minute)})
	}
	return e
}

// 실패한 훈련도 한 장이 나오고, 실패라고 크게 적힌다.
func TestFailedReport(t *testing.T) {
	e := sample()
	e.Items = []core.ItemLog{{Item: "i_db", Name: "주문 DB", Text: "되살리지 못했습니다: 저장소에 닿지 않음"}}
	e.Result = e.Summary()
	h, err := HTML(e, "0.5.0", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"되살리지 못함", "저장소에 닿지 않음", "되살려 원본과 같다고 확인한 것이 없습니다", "넘김"} {
		if !strings.Contains(h, want) {
			t.Errorf("%q가 없다", want)
		}
	}
	if strings.Contains(h, "모두 같음") {
		t.Error("실패했는데 같다고 한다")
	}
}

// 이름은 남이 지었을 수 있다. HTML로도, 엑셀의 수식으로도 돌지 않는다.
func TestNamesAreNotCode(t *testing.T) {
	e := sample()
	e.Name = `<img src=x onerror=alert(1)>`
	e.Items = []core.ItemLog{{Item: "i_db", Name: `=HYPERLINK("http://x","y")`, Text: "a,\"b\"\n+1"}}
	h, err := HTML(e, "0.5.0", "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(h, "<img") {
		t.Error("이름이 HTML로 돈다")
	}
	r := csv.NewReader(strings.NewReader(strings.TrimPrefix(CSV(e, ""), "\ufeff")))
	r.FieldsPerRecord = -1
	all, err := r.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range all {
		for _, c := range l {
			if c != "" && strings.ContainsRune("=+-@", rune(c[0])) {
				t.Errorf("수식이 된다: %q", c)
			}
		}
	}
}

// 글 방향을 뒤집는 글자는 눈에 보이게 나오고, 전각 수식 글자도 글로 읽힌다.
func TestTrickyLetters(t *testing.T) {
	e := sample()
	e.Items = []core.ItemLog{{Item: "i_db", Name: "급여\u202exslx.exe", Text: "a"}}
	h, err := HTML(e, "0.5.0", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{h, CSV(e, "")} {
		if strings.ContainsRune(s, '\u202e') || !strings.Contains(s, "‹202e›") {
			t.Error("글 방향을 뒤집는 글자가 그대로 나온다")
		}
	}
	for _, s := range []string{"=1", "＝1", "＋1", "－1", "＠x", "\n=1", "\t=1"} {
		if c := strings.TrimPrefix(safe(s), `"`); !strings.HasPrefix(c, "'") {
			t.Errorf("%q가 수식으로 읽힐 수 있다", s)
		}
	}
	if safe("") != "" || safe("주문 DB") != "주문 DB" {
		t.Error("멀쩡한 칸이 바뀐다")
	}
}
