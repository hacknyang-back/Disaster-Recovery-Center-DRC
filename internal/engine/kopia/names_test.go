package kopia

import "testing"

// 사본 속 이름을 믿지 않는다. 여기의 나쁜 목록은 모두 되살릴 폴더 밖에 쓰게 만들 수 있는 모양이다.
func TestNames(t *testing.T) {
	try := func(lines string) string {
		n := &names{prefix: "ab/", seen: map[[16]byte]bool{}}
		for i := range lines { // 어디서 끊겨 와도 같아야 한다
			_, _ = n.Write([]byte{lines[i]})
		}
		n.line()
		return n.bad
	}
	for name, s := range map[string]string{
		"보통":         "ab/가/\nab/가/나.txt\nab/..점 둘\nab/다..\n",
		"줄바꿈이 있는 이름": "ab/줄\n바꿈\nab/x\n",
		"비어 있음":      "",
	} {
		if bad := try(s); bad != "" {
			t.Errorf("%s: 멀쩡한데 거절했다: %q", name, bad)
		}
	}
	for name, s := range map[string]string{
		"윗폴더":              "ab/../x\n",
		"깊은 윗폴더":           "ab/a/\nab/a/../../x\n",
		"윗폴더라는 폴더":         "ab/../\nab/../x\n",
		"점 하나":             "ab/./x\n",
		"뿌리":               "ab//etc/x\n",
		"이름 속의 빗금":         "ab/링크/x\n",
		"링크 밑":             "ab/링크\nab/링크/x\n",
		"링크와 폴더가 같은 이름":    "ab/a\nab/a/\nab/a/x\n",
		"줄바꿈으로 폴더인 척":      "ab/a\nab/y\nab/a/\nab/a/x\n",
		"줄바꿈 뒤에 숨긴 윗폴더":    "ab/줄\nab/../x\n",
		"목록이 도중에 다른 것을 말함": "cd/x\n",
	} {
		if try(s) == "" {
			t.Errorf("%s: 통과했다", name)
		}
	}
}
