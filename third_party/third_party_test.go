package third_party

import (
	"os"
	"runtime"
	"strings"
	"testing"
)

// 설치 스크립트가 받는 엔진과 코드가 아는 엔진이 같아야 한다.
func TestInstallerUsesThePinnedEngine(t *testing.T) {
	if runtime.GOOS+"/"+runtime.GOARCH != "linux/amd64" {
		t.Skip("linux/amd64의 것을 본다")
	}
	b, err := os.ReadFile("../packaging/linux/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	e := PinnedEngine()
	url := strings.ReplaceAll(e.File.URL, e.Version, "$KOPIA")
	for _, want := range []string{"\nKOPIA=" + e.Version + "\n", "\nKOPIA_SHA=" + e.File.ArchiveSHA256 + "\n", "\nKOPIA_URL=\"" + url + "\"\n"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("install.sh에 %q가 없다", want)
		}
	}
}
