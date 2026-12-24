package hcore

import (
	"context"
	"os"
	"sync"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/service/filemanager"
)

const (
	logLimit = 4 << 20
	logPause = 5 * time.Second
)

// logKeeper keeps sing-box's log from filling the disk. sing-box only ever adds
// to the file, and a session can last for weeks.
type logKeeper struct {
	path   string // empty when the log does not go to a file
	access sync.Mutex
	cancel context.CancelFunc
}

var _ adapter.LifecycleService = (*logKeeper)(nil)

func newLogKeeper(ctx context.Context, options *option.LogOptions) *logKeeper {
	if options == nil || options.Disabled {
		return &logKeeper{}
	}
	switch options.Output {
	case "", "stdout", "stderr":
		return &logKeeper{}
	}
	return &logKeeper{path: filemanager.BasePath(ctx, options.Output)}
}

func (k *logKeeper) Name() string { return "log keeper" }

func (k *logKeeper) Start(stage adapter.StartStage, scope *adapter.Scope) error {
	if stage == adapter.StartStateInitialize {
		k.begin(logLimit, logPause)
		scope.Add(k.end)
	}
	return nil
}

// begin is called before sing-box starts, too: a start can go wrong in a way
// that writes without end.
func (k *logKeeper) begin(limit int64, pause time.Duration) {
	k.access.Lock()
	defer k.access.Unlock()
	if k.path == "" || k.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	k.cancel = cancel
	go func() {
		ticker := time.NewTicker(pause)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			if info, err := os.Stat(k.path); err == nil && info.Mode().IsRegular() && info.Size() > limit {
				os.Truncate(k.path, 0) // sing-box appends, and so goes on at the beginning
			}
		}
	}()
}

func (k *logKeeper) end() error {
	k.access.Lock()
	defer k.access.Unlock()
	if k.cancel != nil {
		k.cancel()
		k.cancel = nil
	}
	return nil
}
