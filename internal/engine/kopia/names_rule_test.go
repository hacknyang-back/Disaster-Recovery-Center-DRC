package kopia

import (
	"strings"
	"testing"
)

// Windows가 다르게 읽는 이름은 하나도 빠짐없이 거절하고, 멀쩡한 이름은 하나도 거절하지 않는다. 어느 운영체제에서 돌려도 같다.
func TestBadOnWindows(t *testing.T) {
	for _, n := range []string{`..\x`, `a\b`, "C:x", "a:b", "보고서.txt:숨은것", "CON", "con", "a/NUL", "aux.txt", "NUL.tar.gz", "CON .txt", "com1", "LPT9.x", "COM¹", "conin$", "보고서.", "빈칸 ", "폴더./a", "폴더 /a",
		"a?", "a*", `a"b`, "<a>", "a|b", "a\x01b", "a\nb", "a\xff", strings.Repeat("가", 256), strings.Repeat("😀", 128), "a//b"} {
		if !BadOnWindows(n) {
			t.Errorf("받았다: %q", n)
		}
	}
	for _, n := range []string{"a", "가게 자료/계약서.txt", ".숨김", "..a", "a..b", "콘.txt", "CONSOLE", "COM", "COM10", "LPTX", "nul-1", "😀 이모지", " 앞 빈칸", "a.b.c", "[1] #2 100%!.txt", strings.Repeat("가", 255), strings.Repeat("😀", 127)} {
		if BadOnWindows(n) {
			t.Errorf("멀쩡한 이름을 거절했다: %q", n)
		}
	}
	if Fold("aB/가é") != Fold("Ab/가É") || Fold("a") == Fold("b") {
		t.Error("크기만 다른 이름을 가르지 못한다")
	}
}
