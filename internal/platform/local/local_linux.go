// Package local 은 지금 운영체제의 약속을 고른다.
package local

import (
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/linux"
)

func New(secrets string) platform.Platform { return linux.Linux{Secrets: secrets} }

// Init 은 모든 프로그램이 맨 처음에 부른다.
func Init() { linux.Init() }
