package app

import (
	"errors"
	"os"
	"time"
)

type loadStatus struct {
	Gentle bool      `json:"gentle"`
	Until  time.Time `json:"until,omitzero"`
}

func (a *App) windowsLoad() loadStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.currentLoad()
}

func (a *App) currentLoad() loadStatus {
	v := loadStatus{Gentle: a.loadMode.Gentle}
	if a.now().Before(a.pauseUntil) {
		v.Until = a.pauseUntil
	}
	return v
}

// 진행 중인 VSS, 잠금 연장과 복원은 중단하지 않는다. 일시정지는 다음 작업부터
// 적용하며 반복 요청이 종료 시각을 뒤로 밀지 않는다.
func (a *App) setLoad(action string) (loadStatus, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch action {
	case "gentle", "normal":
		if err := writeFile(a.path("windows-load"), []byte(action)); err != nil {
			return loadStatus{}, err
		}
		a.loadMode.Gentle = action == "gentle"
	case "pause":
		if !a.now().Before(a.pauseUntil) {
			a.pauseUntil = a.now().Add(30 * time.Minute)
		}
	case "resume":
		a.pauseUntil = time.Time{}
	default:
		return loadStatus{}, errors.New("일반, 저부하, 일시정지 또는 재개를 고르세요")
	}
	for _, wake := range []chan struct{}{a.wake, a.wakeFar} {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	return a.currentLoad(), nil
}

func (a *App) readLoad() error {
	data, err := os.ReadFile(a.path("windows-load"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	a.loadMode.Gentle = string(data) == "gentle"
	return nil
}
func heldJob(j *Job) bool { return j.Kind == "backup" || j.Kind == "copy" }
