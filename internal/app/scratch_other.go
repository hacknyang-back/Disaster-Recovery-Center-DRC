//go:build !windows

package app

import "os"

func (a *App) prepareTemp() error {
	for _, d := range []string{"tmp", "work"} {
		removeAll(a.path(d))
		if err := os.MkdirAll(a.path(d), 0700); err != nil {
			return err
		}
	}
	return nil
}
