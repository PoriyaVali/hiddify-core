package hcore

import (
	"fmt"
	"os"
	"runtime/pprof"
	"strings"
	"time"

	"github.com/sagernet/sing-box/log"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func logLevel(level LogLevel, msg string) {
	switch level {
	case LogLevel_FATAL:
		log.Error(msg)
	case LogLevel_TRACE:
		log.Trace(msg)
	case LogLevel_DEBUG:
		log.Debug(msg)
	case LogLevel_INFO:
		log.Info(msg)
	case LogLevel_WARNING:
		log.Warn(msg)
	case LogLevel_ERROR:
		log.Error(msg)
	default:
		log.Debug(msg)
	}
}

// Log writes a line of the core's own: into sing-box's log, and to the app.
func Log(level LogLevel, typ LogType, message ...any) {
	if level < static.logLevel {
		return
	}
	text := fmt.Sprint(message...)
	logLevel(level, fmt.Sprintf("H %v %v", typ, text))
	publishLog(level, typ, text)
}

// publishLog tells the app of a line, and writes it nowhere else.
func publishLog(level LogLevel, typ LogType, text string) {
	static.logObserver.Publish(&LogMessage{
		Level:   level,
		Type:    typ,
		Time:    timestamppb.New(time.Now()),
		Message: text,
	})
}

// isOwnLine tells whether sing-box hands back a line that Log gave to it. It
// arrives as "DEBUG[0046] H CORE text", with or without colours.
func isOwnLine(message string) bool {
	_, text, _ := strings.Cut(message, "] ")
	mark, rest, _ := strings.Cut(text, " ")
	typ, _, _ := strings.Cut(rest, " ")
	_, known := LogType_value[typ]
	return mark == "H" && known
}

func (s *CoreService) LogListener(req *LogRequest, stream grpc.ServerStreamingServer[LogMessage]) error {
	logSub := static.logObserver.Subscribe(1024) // lines come in bursts
	defer static.logObserver.Unsubscribe(logSub)

	for {
		select {
		case <-stream.Context().Done():
			return nil
		case info := <-logSub:
			if info.Level < req.Level {
				continue
			}
			stream.Send(info)
			// case <-time.After(500 * time.Millisecond):
		}
	}
}

func dumpGoroutinesToFile(path string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()

	return pprof.Lookup("goroutine").WriteTo(f, 2)
}
