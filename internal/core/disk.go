package core

const (
	sharedPct, sharedMost = 15, 10 << 30 // 운영 DB와 같은 디스크
	ownPct, ownMost       = 5, 5 << 30   // 우리만 쓰는 디스크
)

// DiskFloor 는 크기가 all인 디스크에 언제나 남겨 둘 빈자리다. 비율로만 정하면 1TB 디스크에 140GB가 비어 있어도 모자란다고 하게 되므로 끝을 둔다.
func DiskFloor(all int64, shared bool) int64 {
	if shared {
		return min(all/100*sharedPct, sharedMost)
	}
	return min(all/100*ownPct, ownMost)
}
