package kopia

import (
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
	"strings"
	"testing"
)

func TestWindowsHideAccess(t *testing.T) {
	x := session{sec: engine.Secrets{AccessKey: "synthetic-id", SecretKey: engine.NewSecret("synthetic-secret"), Password: engine.NewSecret("123")}}
	if got := x.hide("synthetic-id synthetic-secret 123"); strings.Contains(got, "synthetic") || strings.Contains(got, "123") {
		t.Fatal("오류에 인증 정보가 남았다")
	}
}
