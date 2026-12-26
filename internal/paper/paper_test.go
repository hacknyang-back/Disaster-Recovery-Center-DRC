package paper

import (
	"strings"
	"testing"
)

func TestTypos(t *testing.T) {
	for range 200 {
		p := NewPassword()
		var typed []string
		for _, l := range Lines(p) {
			typed = append(typed, strings.Join(l, " "))
		}
		text := strings.Join(typed, "\n")
		if got, err := Read(strings.ToUpper(text)); err != nil || got != p {
			t.Fatalf("제대로 쳤는데 틀렸다고 한다: %v", err)
		}
		if got, err := Read(p); err != nil || got != p {
			t.Fatal("확인 글자 없이도 읽어야 한다")
		}
		b := []byte(strings.Join(strings.Fields(text), ""))
		for i := range b { // 한 글자를 다른 글자로 바꾼 모든 경우
			for _, c := range []byte(abc) {
				if c != b[i] {
					x := append([]byte{}, b...)
					x[i] = c
					if _, err := Read(string(x)); err == nil {
						t.Fatalf("%d번째 글자를 틀렸는데 모른다", i)
					}
				}
			}
			if i%17 < 15 && b[i] != b[i+1] { // 옆 글자와 뒤바뀜
				x := append([]byte{}, b...)
				x[i], x[i+1] = x[i+1], x[i]
				if _, err := Read(string(x)); err == nil {
					t.Fatal("뒤바뀐 글자를 모른다")
				}
			}
		}
	}
	for _, bad := range []string{"", "abcd", strings.Repeat("0", 32), strings.Repeat("a", 33)} {
		if _, err := Read(bad); err == nil {
			t.Errorf("%q를 받았다", bad)
		}
	}
}
