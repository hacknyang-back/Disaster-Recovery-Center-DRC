package kopia

import (
	"path"
	"runtime"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// Windows는 어떤 이름을 적힌 그대로 읽지 않는다. "a:b"는 a 파일에 숨은 다른 내용이 되고, "보고서."는 "보고서"가 되고, "CON"은 화면이고,
// "..\x"의 \는 폴더를 가르는 글자다. 크기만 다른 글자(A와 a)는 같은 이름이다. 그런 이름이 사본에 있으면 되살릴 폴더 밖이나 다른 파일에 쓰게 된다.

var devices = func() map[string]bool {
	m := map[string]bool{"CON": true, "PRN": true, "AUX": true, "NUL": true, "CONIN$": true, "CONOUT$": true, "CLOCK$": true}
	for _, d := range []string{"COM", "LPT"} {
		for _, n := range "0123456789¹²³" {
			m[d+string(n)] = true
		}
	}
	return m
}()

// BadOnWindows 는 "/"로 나눈 이름에 Windows가 다르게 읽는 조각이 있는지다.
func BadOnWindows(name string) bool {
	if !utf8.ValidString(name) {
		return true
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == "" || strings.ContainsAny(part, `\:*?"<>|`) || strings.ContainsFunc(part, func(r rune) bool { return r < 0x20 }) ||
			strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") || len(utf16.Encode([]rune(part))) > 255 {
			return true
		}
		stem, _, _ := strings.Cut(part, ".") // "NUL.tar.gz"도 NUL이다
		if devices[strings.ToUpper(strings.TrimRight(stem, " "))] {
			return true
		}
	}
	return false
}

// Fold 는 Windows에서 같은 이름이 되는 것들을 한 글로 만든다.
func Fold(name string) string { return strings.Map(unicode.ToUpper, name) }

// badHere 와 foldHere 는 지금 운영체제의 규칙이다. 리눅스에서는 아무것도 더 막지 않는다.
func badHere(name string) bool { return runtime.GOOS == "windows" && BadOnWindows(path.Clean(name)) }

func foldHere(name string) string {
	if runtime.GOOS == "windows" {
		return Fold(name)
	}
	return name
}
