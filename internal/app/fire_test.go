//go:build linux

package app

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/fire"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/rescue"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/s3/s3test"
)

// 줄마다 해시를 내어 순서대로 다시 해시한다. 제품이 쓰는 셈과 다른 길이다. 시각은 보는 쪽의 시간대에 따라 글자가 달라지므로 숫자로 바꾼다. 시험하는 쪽만 이 답을 갖고 있다.
const allOrders = `select count(*)||' '||sum("금액")||' '||md5(string_agg(md5(concat_ws('|', id, "손님", "금액", extract(epoch from "때"))), '' order by id)) from "주문"`

// 사무실이 불탔다: 새 컴퓨터에는 새로 받은 노아, 복구 종이, 다른 장소뿐이다.
func TestOfficeBurned(t *testing.T) {
	w := newDB(t)
	src := filepath.Join(filepath.Dir(w.dir), "첨부 파일")
	put(t, src, map[string]string{"계약/갑.txt": "갑과 을", "사진/ㄱ.bin": strings.Repeat("\x00\xff빛", 40000), "빈 파일": ""})
	files, err := w.a.AddFolder(src, "첨부 파일")
	must(t, err)
	srv := s3test.New(t, 30, farPrefix)
	w.ok(w.a.Backup(w.item))
	w.ok(w.a.Backup(files))
	id, _ := w.far(srv, true)
	w.pg.SQL("shop", `insert into "주문"("손님","금액") select 7, i*3 from generate_series(1,333) i`)
	w.log()
	w.ok(w.a.Copy(id))
	want := w.pg.One("shop", allOrders)
	_, p, err := w.a.MakePaper("")
	must(t, err)

	// 불이 나기 직전에 누가 다른 장소까지 건드렸다. 덮고 숨겼지만 잠긴 지난 판은 못 지웠다
	time.Sleep(2100 * time.Millisecond)
	srv.Wreck(farPrefix)

	desk := t.TempDir()
	noah := filepath.Join(desk, "noah")
	must(t, os.MkdirAll(filepath.Join(noah, "engine"), 0o755))
	for from, to := range map[string]string{os.Getenv("DRC_TEST_KOPIA"): "engine/kopia", filepath.Join(bin, "drc-fetch"): "drc-fetch", filepath.Join(bin, "drc-drill"): "drc-drill"} {
		b, err := os.ReadFile(from)
		must(t, err)
		must(t, os.WriteFile(filepath.Join(noah, to), b, 0o755))
	}
	if out, err := exec.Command("go", "build", "-o", filepath.Join(noah, "drc"), "../../cmd/drc").CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	must(t, os.WriteFile(filepath.Join(desk, "paper.json"), p.JSON(), 0o600))

	real, _ := os.UserHomeDir()
	pc := fire.NewPC{Desk: desk, PG: filepath.Dir(w.pg.Bin), Gone: []string{w.dir, filepath.Join(w.dir, "target.json"), filepath.Join(w.dir, "ledger.jsonl"), filepath.Join(w.dir, "secrets"), w.dst, src, w.pg.Dir, os.Getenv("DRC_TEST_KOPIA"), real, srv.Dir}}
	w.pg.Stop()
	var out bytes.Buffer
	t0 := time.Now()
	err = pc.Run(ctx, nil, &out, "./noah/drc", "rescue", "--into", "/home/new/되살림", "--paper", "/home/new/paper.json", "--pg", fire.PGBin, "--report", "/home/new/report.json")
	t.Logf("%s\n%s", time.Since(t0).Round(time.Second), out.String())
	must(t, err)
	b, err := os.ReadFile(filepath.Join(desk, "report.json"))
	must(t, err)
	var rs []rescue.Result
	must(t, json.Unmarshal(b, &rs))
	if len(rs) != 2 {
		t.Fatalf("%+v", rs)
	}
	for _, r := range rs {
		at := filepath.Join(desk, strings.TrimPrefix(r.Path, fire.Home))
		if !r.OK || !strings.Contains(strings.Join(r.Notes, " "), "누가 저장소를 건드렸습니다") {
			t.Errorf("%+v", r)
		}
		if r.Item == files {
			if o, err := exec.Command("diff", "-r", src, at).CombinedOutput(); err != nil {
				t.Errorf("파일이 다르다: %s", o)
			}
			continue
		}
		if got := w.query(filepath.Join(at, "data"), allOrders); got != want {
			t.Errorf("주문이 다르다: %s, 원본 %s", got, want)
		}
		if r.Kind != "postgres" || r.DB == nil {
			t.Errorf("%+v", r)
		}
	}
}
