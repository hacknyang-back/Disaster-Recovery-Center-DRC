//go:build !linux && !windows

package proc

// fence 는 Windows 자리가 만든다(0.3). 그 전에는 되살리기 앞에서 사본 속 이름을 확인하는 것만 있다.
func fence([]string) error { return ErrNoFence }
