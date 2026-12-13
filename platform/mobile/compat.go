package mobile

import (
	"github.com/hiddify/hiddify-core/v2/hcore"
	"github.com/hiddify/hiddify-core/v2/hutils"
)

// SetMemoryLimit and RedirectStderr were exported from libbox until sing-box
// 1.14 removed them; the Android app calls them through this package now.

func SetMemoryLimit(enabled bool) {
	hcore.SetMemoryLimit(enabled)
}

func RedirectStderr(path string) error {
	return hutils.RedirectStderr(path)
}
