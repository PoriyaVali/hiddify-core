package hcore

import (
	"fmt"
	"runtime/debug"

	"github.com/hiddify/hiddify-core/v2/config"
	"github.com/sagernet/sing-box/log"
)

func errorWrapper(state MessageType, err error) (*CoreInfoResponse, error) {
	Log(LogLevel_FATAL, LogType_CORE, err.Error())
	return StopAndAlert(state, err.Error()), err
}

// StopAndAlert stops the core and tells the app why, once.
func StopAndAlert(msgType MessageType, message string) *CoreInfoResponse {
	if ss := static.StartedService; ss != nil {
		ss.CloseService()
		static.StartedService = nil
	}
	return SetCoreStatus(CoreStates_STOPPED, msgType, message)
}

// recovered turns a panic into an error of the call it happened in. That call
// fails; the tunnel, which runs in the same process, stays up.
func recovered(name string, err *error) {
	if r := recover(); r != nil {
		*err = fmt.Errorf("%s panic: %v\n%s", name, r, debug.Stack())
		Log(LogLevel_ERROR, LogType_CORE, (*err).Error())
	}
}

func Close(mode SetupMode) error {
	defer config.DeferPanicToError("close", func(err error) {
		Log(LogLevel_FATAL, LogType_CORE, err.Error())
		StopAndAlert(MessageType_UNEXPECTED_ERROR, err.Error())
	})
	log.Debug("[Service] Closing")

	_, err := Stop()
	CloseGrpcServer(mode)

	return err
}

// func (s *CoreService) Status(ctx context.Context, empty *hcommon.Empty) (*CoreInfoResponse, error) {
// 	return Status()
// }
