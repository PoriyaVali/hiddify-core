package hcore

import (
	"github.com/hiddify/hiddify-core/v2/service_manager"
	"github.com/sagernet/sing-box/adapter"
)

type hiddifyMainServiceManager struct{}

var _ adapter.LifecycleService = (*hiddifyMainServiceManager)(nil)

func (h *hiddifyMainServiceManager) Name() string { return "hiddifyMainServiceManager" }
func (h *hiddifyMainServiceManager) Start(stage adapter.StartStage, scope *adapter.Scope) error {
	switch stage {
	case adapter.StartStateInitialize:
		// sing-box 1.14 no longer calls Close on services; register it so
		// OnMainServiceClose still runs whenever the box shuts down.
		scope.Add(h.Close)
	case adapter.StartStateStarted:
		return service_manager.OnMainServiceStart()
	}
	return nil
}

func (h *hiddifyMainServiceManager) Close() error {
	return service_manager.OnMainServiceClose()
}
