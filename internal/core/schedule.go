package core

import (
	"strconv"
	"strings"
	"time"
)

// interval 은 새 자료가 저장되는 간격이다. DB는 변경 기록의 간격을 쓴다.
func (s Schedule) interval() (time.Duration, string) {
	if s.LogEveryMin > 0 {
		return time.Duration(s.LogEveryMin) * time.Minute, "log"
	}
	kind, arg, _ := strings.Cut(s.Full, "@")
	switch kind {
	case "manual":
		return 0, "manual"
	case "daily":
		if _, _, ok := clock(arg); ok {
			return 24 * time.Hour, "daily"
		}
	case "every":
		if n, err := strconv.Atoi(arg); err == nil && n > 0 {
			return time.Duration(n) * time.Minute, "every"
		}
	}
	return 0, ""
}

// Valid 는 읽을 수 있는 일정인지 본다.
func (s Schedule) Valid() bool {
	full := Schedule{Full: s.Full}
	_, plan := full.interval()
	return plan != "" && s.LogEveryMin >= 0
}

// nextFrom 은 last 뒤에 새 사본이 있어야 하는 시각이다.
func (s Schedule) nextFrom(last time.Time, log bool) time.Time {
	if log && s.LogEveryMin > 0 {
		return last.Add(time.Duration(s.LogEveryMin) * time.Minute)
	}
	return Schedule{Full: s.Full}.NextFull(last)
}

// NextFull 은 last 뒤에 처음 오는 전체 백업의 시각이다. 정해 둔 시각이 없으면 아주 먼 날이다.
func (s Schedule) NextFull(last time.Time) time.Time {
	kind, arg, _ := strings.Cut(s.Full, "@")
	switch kind {
	case "daily":
		if h, m, ok := clock(arg); ok {
			l := last.In(KST)
			t := time.Date(l.Year(), l.Month(), l.Day(), h, m, 0, 0, KST)
			if !t.After(l) {
				t = t.AddDate(0, 0, 1)
			}
			return t
		}
	case "every":
		if n, err := strconv.Atoi(arg); err == nil && n > 0 {
			return last.Add(time.Duration(n) * time.Minute)
		}
	}
	return time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)
}

func clock(s string) (h, m int, ok bool) {
	t, err := time.Parse("15:04", s)
	return t.Hour(), t.Minute(), err == nil
}
