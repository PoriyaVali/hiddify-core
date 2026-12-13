package hcore

import (
	"github.com/sagernet/sing-box/adapter"
	N "github.com/sagernet/sing/common/network"
)

// groupNow returns the tag a group currently uses for TCP. sing-box 1.14
// replaced OutboundGroup.Now() with Selected(network).
func groupNow(group adapter.OutboundGroup) string {
	if group == nil {
		return ""
	}
	selected := group.Selected(N.NetworkTCP)
	if selected == nil {
		return ""
	}
	return selected.Tag()
}
