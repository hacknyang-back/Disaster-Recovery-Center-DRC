package kopia

import "testing"

// 공통의 TestNames는 끝이 점인 이름, 줄바꿈이 든 이름을 멀쩡하다고 본다. 리눅스에서는 맞지만 Windows에서는 거절해야 한다. 나쁜 목록은 Windows에서도 모두 거절해야 한다.
func TestNamesWindows(t *testing.T) {
	try := func(lines string) string {
		n := &names{prefix: "ab/", seen: map[[16]byte]bool{}}
		for _, b := range []byte(lines) { // 어디서 끊겨 와도 같아야 한다
			_, _ = n.Write([]byte{b})
		}
		n.line()
		return n.bad
	}
	for name, s := range map[string]string{"보통": "ab/가/\nab/가/나.txt\nab/..점 둘\nab/다..라\n", "비어 있음": "", "같은 이름이 다른 폴더에": "ab/A/\nab/A/x\nab/x\n"} {
		if bad := try(s); bad != "" {
			t.Errorf("%s: 멀쩡한데 거절했다: %q", name, bad)
		}
	}
	for name, s := range map[string]string{
		"윗폴더": "ab/../x\n", "깊은 윗폴더": "ab/a/\nab/a/../../x\n", "점 하나": "ab/./x\n", "뿌리": "ab//etc/x\n", "링크 밑": "ab/링크\nab/링크/x\n",
		"링크와 폴더가 같은 이름": "ab/a\nab/a/\nab/a/x\n", "줄바꿈": "ab/줄\n바꿈\nab/x\n", "줄바꿈 뒤에 숨긴 윗폴더": "ab/줄\nab/../x\n", "목록이 도중에 다른 것을 말함": "cd/x\n",
		"크기만 다른 글자": "ab/A.txt\nab/a.TXT\n", "링크와 크기만 다른 폴더": "ab/LINK\nab/link/\nab/link/x\n", "역슬래시": "ab/a\\b\n", "드라이브": "ab/C:x\n", "장치": "ab/con\n", "끝의 점": "ab/다..\n", "끝의 빈칸": "ab/다 \n",
	} {
		if try(s) == "" {
			t.Errorf("%s: 통과했다", name)
		}
	}
}
