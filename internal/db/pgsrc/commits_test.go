package pgsrc

import (
	"fmt"
	"testing"
)

// 두 단계 작업의 이름 안에 "바로 이 자리에서 끝난 작업"이라고 적어 두어도 속지 않는다.
func TestCommitsFirst(t *testing.T) {
	real := "rmgr: Transaction len (rec/tot):     34/    34, tx:        750, lsn: 0/03000100, prev 0/030000D8, desc: COMMIT 2030-01-01 00:00:00.000000 UTC\n"
	for i, c := range []struct {
		out  string
		want bool
	}{
		{real, true},
		{"rmgr: Transaction len (rec/tot):     90/    90, tx:        750, lsn: 0/03000100, prev 0/030000D8, desc: PREPARE gid x\n" + real, false},
		{"rmgr: Transaction len (rec/tot):     90/    90, tx:        750, lsn: 0/03000100, prev 0/030000D8, desc: PREPARE gid x desc: COMMIT 2000-01-01 00:00:00.000000 UTC\n" + real, false},
	} {
		var got commits
		fmt.Fprint(&got, c.out)
		if len(got.all) != 1 || got.first != c.want {
			t.Errorf("%d: %+v", i, got)
		}
	}
}
