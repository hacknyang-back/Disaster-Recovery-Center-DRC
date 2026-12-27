package core

import "fmt"

// DiffDB 는 되살린 것(b)을 원본의 기록(a)과 견준다.
func DiffDB(a, b DBSum, r *DBCompare) {
	name := func(n string) {
		if len(r.Names) < 20 {
			r.Names = append(r.Names, a.Name+"."+n)
		}
	}
	got := map[string]TableSum{}
	for _, t := range b.Tables {
		got[t.Name] = t
	}
	for _, t := range a.Tables {
		r.Tables++
		g, ok := got[t.Name]
		delete(got, t.Name)
		switch {
		case !ok:
			r.Mismatch++
			name(t.Name + " (없음)")
		case t.Why == "volatile":
			r.Volatile++
		case t.Why != "":
			r.Skipped++
			name(t.Name)
		case g.Why == "unreadable": // 원본에서는 읽혔다
			r.Mismatch++
			name(t.Name + " (되살린 것을 읽지 못함)")
		case g.Why != "": // 되살린 쪽에서 못 셌다
			r.Skipped++
			name(t.Name)
		case t.Rows == g.Rows && t.A == g.A && t.B == g.B:
			r.ContentEqual++
		default:
			r.Mismatch++
			name(fmt.Sprintf("%s (원본 %d건, 되살린 것 %d건)", t.Name, t.Rows, g.Rows))
		}
	}
	for n := range got { // 원본에 없던 표
		r.Tables++
		r.Mismatch++
		name(n + " (원본에 없음)")
	}
	have := map[string]TableSum{}
	for _, t := range b.Schema {
		have[t.Name] = t
	}
	for _, t := range a.Schema {
		if g := have[t.Name]; g != t {
			r.SchemaEqual = false
			name(t.Name)
		}
	}
	if len(a.Schema) == 0 || len(a.Schema) != len(b.Schema) {
		r.SchemaEqual = false
	}
}
