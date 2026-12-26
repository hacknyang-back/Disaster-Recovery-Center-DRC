// Package web 은 화면 파일이다. 모두 실행 파일 안에 들어간다. 바깥 네트워크에서 아무것도 받지 않는다.
package web

import "embed"

//go:embed all:static
var Files embed.FS
