package engine

import (
	"slices"
	"strconv"
	"time"
)

var kst = time.FixedZone("KST", 9*3600)

// KindLog 는 DB의 변경 기록 사본이다. 새것은 앞의 것을 모두 품고 있어, 남길 전체 사본마다 그것을 이어 돌릴 수 있는 가장 새 것 하나면 된다.
const KindLog = "log"

// Covers 는 이 변경 기록 사본이 그 전체 사본부터 이어지는지다. from은 담긴 첫 조각의 이름이고 뒤 16자가 자리다. end는 어디까지 담겼는지다.
// line은 끊김 없이 받은 한 줄마다 새로 짓는 번호다. DB의 고유 번호와 자리만 보면 안 된다: 되살린 DB로 운영을 이으면 고유 번호는 그대로이고
// 자리는 뒤로 돌아간다. 새 줄이 옛 줄을 품는다고 잘못 알면, 사고 직전의 기록을 "낡았다"고 지운다.
// 우리 시계의 앞뒤도 보지 않는다. 시계가 하루 앞섰던 날의 사본이 그 뒤의 것을 모두 가로챈다.
func Covers(log, base Snapshot) bool {
	l, b := log.Tags, base.Tags
	return l["kind"] == KindLog && l["item"] == b["item"] && l["system"] == b["system"] && l["line"] == b["line"] && l["line"] != "" &&
		len(l["from"]) == 24 && len(b["from"]) == 24 && l["from"][8:] <= b["from"][8:] && len(l["end"]) == 16 && l["end"] >= b["end"]
}

// DBKind 는 전체 사본에 든 DB의 종류다. 0.5까지는 PostgreSQL뿐이라 적지 않았다.
func DBKind(s Snapshot) string {
	if k := s.Tags["db"]; k == "mariadb" || k == "mysql" {
		return k
	}
	return "postgres"
}

// DBAt 은 DB 서버의 시계로 본 때다. 전체 사본이면 다 뜬 때, 변경 기록이면 담긴 끝이다. 적혀 있지 않으면 저장한 때다.
func (s Snapshot) DBAt() time.Time {
	if n, err := strconv.ParseInt(s.Tags["at"], 10, 64); err == nil {
		return time.UnixMilli(n).UTC()
	}
	return s.Start
}

func oldLogs(all []Snapshot, gone map[string]bool, k KeepRule) (out []string) {
	keep, last := map[string]bool{}, map[string]Snapshot{}
	newest := func(key string, s Snapshot) {
		if o, ok := last[key]; !ok || s.Tags["end"] >= o.Tags["end"] {
			last[key] = s
		}
	}
	for _, s := range all {
		if s.Tags["kind"] != KindLog {
			continue
		}
		for _, b := range all {
			if b.Tags["kind"] == "base" && !gone[b.ID] && Covers(s, b) {
				newest(b.ID, s)
			}
		}
	}
	latest := map[string]Snapshot{} // 항목마다 가장 나중에 담은 것
	for _, s := range all {
		if o, ok := latest[s.Tags["item"]]; s.Tags["kind"] == KindLog && (!ok || !s.Start.Before(o.Start)) {
			latest[s.Tags["item"]] = s
		}
	}
	for _, s := range last {
		keep[s.ID] = true
	}
	for _, s := range latest {
		keep[s.ID] = true
	}
	for _, s := range all {
		if s.Tags["kind"] == KindLog && !keep[s.ID] && !slices.Contains(k.Always, s.ID) {
			out = append(out, s.ID)
		}
	}
	return
}

// Expired 는 보관 규칙에 맞지 않아 지워도 되는 사본의 번호다. 날마다, 주마다, 달마다 가장 새 것을 남긴다.
// 항목마다 가장 새 사본과 그 앞 48시간의 사본은 규칙과 상관없이 남긴다. 규칙이 모두 0이면 아무것도 지우지 않는다.
// 되살려 본 사본(Always)도 남긴다. 초록의 근거가 사라지면 안 된다.
// 기록표가 없는 사본은 백업이 끝까지 되지 않은 것이라 견줄 수 없다. 온전한 사본의 자리를 차지하지 못하게 날·주·달을 셀 때 뺀다.
// 기록표 사본(이름표 for)은 주인 사본과 함께 남고 함께 사라진다.
func Expired(all []Snapshot, k KeepRule) (out []string) {
	if k.Daily <= 0 && k.Weekly <= 0 && k.Monthly <= 0 {
		return nil
	}
	by := map[string][]Snapshot{}
	there, gone, full := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, s := range all {
		there[s.ID] = true
		if f := s.Tags["for"]; f != "" {
			full[f] = true
			continue
		}
		if s.Tags["kind"] == KindLog {
			continue
		}
		by[s.RecordAs] = append(by[s.RecordAs], s)
	}
	for _, ss := range by {
		slices.SortFunc(ss, func(a, b Snapshot) int { return b.Start.Compare(a.Start) })
		keep := map[string]bool{}
		for _, s := range ss {
			if ss[0].Start.Sub(s.Start) <= 48*time.Hour || slices.Contains(k.Always, s.ID) {
				keep[s.ID] = true
			}
		}
		count := slices.DeleteFunc(slices.Clone(ss), func(s Snapshot) bool { return !full[s.ID] })
		if len(count) == 0 { // 온전한 것이 하나도 없으면 없는 것보다는 낫다
			count = ss
		}
		mark := func(n int, name func(time.Time) string) {
			seen := map[string]bool{}
			for _, s := range count {
				if d := name(s.Start.In(kst)); !seen[d] && len(seen) < n {
					seen[d] = true
					keep[s.ID] = true
				}
			}
		}
		mark(k.Daily, func(t time.Time) string { return t.Format("2006-01-02") })
		mark(k.Weekly, func(t time.Time) string { y, w := t.ISOWeek(); return time.Date(y, 1, w, 0, 0, 0, 0, kst).String() })
		mark(k.Monthly, func(t time.Time) string { return t.Format("2006-01") })
		for _, s := range ss {
			if !keep[s.ID] {
				out = append(out, s.ID)
				gone[s.ID] = true
			}
		}
	}
	for _, s := range all {
		if f := s.Tags["for"]; f != "" && (gone[f] || !there[f]) {
			out = append(out, s.ID)
		}
	}
	out = append(out, oldLogs(all, gone, k)...)
	slices.Sort(out)
	return
}
