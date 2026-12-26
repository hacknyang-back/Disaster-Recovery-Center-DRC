package engine

import (
	"slices"
	"time"
)

var kst = time.FixedZone("KST", 9*3600)

// KindLog 는 DB의 변경 기록 사본이다. 새것은 앞의 것을 모두 품고 있어, 남길 전체 사본마다 그것을 이어 돌릴 수 있는 가장 새 것 하나면 된다.
const KindLog = "log"

// Covers 는 이 변경 기록 사본이 그 전체 사본부터 이어지는지다. from은 담긴 첫 조각의 이름이고, 뒤 16자가 자리다.
func Covers(log, base Snapshot) bool {
	l, b := log.Tags["from"], base.Tags["from"]
	return log.Tags["kind"] == KindLog && log.Tags["item"] == base.Tags["item"] && log.Tags["system"] == base.Tags["system"] &&
		len(l) == 24 && len(b) == 24 && l[8:] <= b[8:] && !log.Start.Before(base.Start)
}

func oldLogs(all []Snapshot, gone map[string]bool, k KeepRule) (out []string) {
	keep, last := map[string]bool{}, map[string]Snapshot{}
	newest := func(key string, s Snapshot) {
		if o, ok := last[key]; !ok || !s.Start.Before(o.Start) {
			last[key] = s
		}
	}
	for _, s := range all {
		if s.Tags["kind"] != KindLog {
			continue
		}
		newest("item "+s.Tags["item"], s)
		for _, b := range all {
			if b.Tags["kind"] == "base" && !gone[b.ID] && Covers(s, b) {
				newest("base "+b.ID, s)
			}
		}
	}
	for _, s := range last {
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
