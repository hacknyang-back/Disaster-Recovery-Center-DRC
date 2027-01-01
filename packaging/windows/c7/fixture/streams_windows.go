package fixture

import (
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/platform/windows"
	"os"
)

func streams(base *os.Root, n string, e *Entry) error {
	_, more, err := windows.Metadata(base, n)
	e.StreamsKnown, e.Extra = err == nil, more
	return err
}
