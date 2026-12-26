package engine

import (
	"slices"
	"time"
)

var kst = time.FixedZone("KST", 9*3600)

// Expired 는 보관 규칙에 맞지 않아 지워도 되는 사본의 번호다. 날마다, 주마다, 달마다 가장 새 것을 남긴다.
// 항목마다 가장 새 사본과 그 앞 48시간의 사본은 규칙과 상관없이 남긴다. 규칙이 모두 0이면 아무것도 지우지 않는다.
// 되살려 본 사본(Always)도 남긴다. 초록의 근거가 사라지면 안 된다.
// 기록표 사본(이름표 for)은 주인 사본과 함께 남고 함께 사라진다.
func Expired(all []Snapshot, k KeepRule) (out []string) {
	if k.Daily <= 0 && k.Weekly <= 0 && k.Monthly <= 0 {
		return nil
	}
	by := map[string][]Snapshot{}
	there, gone := map[string]bool{}, map[string]bool{}
	for _, s := range all {
		there[s.ID] = true
		if s.Tags["for"] != "" {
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
		mark := func(n int, name func(time.Time) string) {
			seen := map[string]bool{}
			for _, s := range ss {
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
	slices.Sort(out)
	return
}
