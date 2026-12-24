package hcore

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hiddify/hiddify-core/v2/config"
	"github.com/hiddify/hiddify-core/v2/db"
	hcommon "github.com/hiddify/hiddify-core/v2/hcommon"
	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/common/monitoring"
	"github.com/sagernet/sing-box/experimental/libbox"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common/json"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// freshCore gives the test a core of its own, in a directory of its own.
func freshCore(t *testing.T) {
	t.Helper()
	previousStatic, previousServers := static, grpcServer
	static = &HiddifyInstance{
		CoreState:        CoreStates_STOPPED,
		coreInfoObserver: monitoring.NewBroadcaster[*CoreInfoResponse](context.Background()),
		logObserver:      monitoring.NewBroadcaster[*LogMessage](context.Background()),
	}
	grpcServer = make(map[SetupMode]*grpc.Server)
	t.Chdir(t.TempDir())
	require.NoError(t, os.Mkdir("data", 0o755))
	t.Cleanup(func() {
		if static.StartedService != nil {
			static.StartedService.CloseService()
		}
		lines := static.logObserver.Subscribe(100)
		for _, server := range grpcServer {
			server.Stop()
			for line := range lines {
				if line.Message == "Server stopped" {
					break
				}
			}
		}
		static, grpcServer = previousStatic, previousServers
	})
}

// run starts the core with a sing-box configuration.
func run(t *testing.T, content string) {
	t.Helper()
	ctx := libbox.BaseContext(nil)
	options, err := json.UnmarshalExtendedContext[option.Options](ctx, []byte(content))
	require.NoError(t, err)
	static.StartedService, err = NewService(ctx, options)
	require.NoError(t, err)
}

// reader is the app at the other end of a stream. It takes nothing before it is
// told to.
type reader[T any] struct {
	grpc.ServerStream
	ctx   context.Context
	ready chan struct{}
	got   chan *T
}

func newReader[T any](t *testing.T) *reader[T] {
	return &reader[T]{ctx: t.Context(), ready: make(chan struct{}), got: make(chan *T, 10000)}
}

func (r *reader[T]) Context() context.Context { return r.ctx }

func (r *reader[T]) Send(message *T) error {
	<-r.ready
	r.got <- message
	return nil
}

// all returns what arrives until nothing does for a moment.
func (r *reader[T]) all() (messages []*T) {
	close(r.ready)
	for {
		select {
		case message := <-r.got:
			messages = append(messages, message)
		case <-time.After(300 * time.Millisecond):
			return messages
		}
	}
}

// The state that got lost was the newest one: the app went on showing a
// connection that was gone.
func TestTheAppHearsTheLastState(t *testing.T) {
	freshCore(t)
	app := newReader[CoreInfoResponse](t)
	go new(CoreService).CoreInfoListener(nil, app)
	time.Sleep(50 * time.Millisecond)
	for _, state := range []CoreStates{CoreStates_STARTING, CoreStates_STARTED, CoreStates_STOPPING, CoreStates_STOPPED} {
		SetCoreStatus(state, MessageType_EMPTY, "")
	}
	var states []CoreStates
	for _, message := range app.all() {
		states = append(states, message.CoreState)
	}
	require.Equal(t, []CoreStates{CoreStates_STOPPED, CoreStates_STARTING, CoreStates_STARTED, CoreStates_STOPPING, CoreStates_STOPPED}, states)
}

func TestAFailedStartIsReportedOnceWithItsReason(t *testing.T) {
	freshCore(t)
	app := newReader[CoreInfoResponse](t)
	go new(CoreService).CoreInfoListener(nil, app)
	time.Sleep(50 * time.Millisecond)
	static.HiddifyOptions = config.DefaultHiddifyOptions()
	_, err := StartService(libbox.BaseContext(nil), &StartRequest{ConfigContent: `{"outbounds":[{"type":"teleport","tag":"x"}]}`})
	require.ErrorContains(t, err, "teleport")
	var errors []*CoreInfoResponse
	for _, message := range app.all() {
		if message.MessageType != MessageType_EMPTY {
			errors = append(errors, message)
		}
	}
	require.Len(t, errors, 1)
	require.Equal(t, MessageType_ERROR_BUILDING_CONFIG, errors[0].MessageType)
	require.Contains(t, errors[0].Message, "teleport")
}

func TestABurstOfLogLinesArrives(t *testing.T) {
	freshCore(t)
	app := newReader[LogMessage](t)
	go new(CoreService).LogListener(&LogRequest{Level: LogLevel_DEBUG}, app)
	time.Sleep(50 * time.Millisecond)
	writer := new(LogInterface)
	for i := range 500 {
		writer.WriteMessage(log.LevelInfo, fmt.Sprint("line ", i))
	}
	writer.WriteMessage(log.LevelTrace, "detail")
	lines := app.all()
	require.Len(t, lines, 500, "all lines, and not the detail, which the app did not ask for")
	require.Equal(t, "line 499", lines[499].Message)
}

func TestLogLevels(t *testing.T) {
	for level, want := range map[log.Level]LogLevel{
		log.LevelTrace: LogLevel_TRACE, log.LevelDebug: LogLevel_DEBUG, log.LevelInfo: LogLevel_INFO,
		log.LevelWarn: LogLevel_WARNING, log.LevelError: LogLevel_ERROR, log.LevelFatal: LogLevel_FATAL, log.LevelPanic: LogLevel_FATAL,
	} {
		require.Equal(t, want, convertLogLevel(level), log.FormatLevel(level))
	}
}

const groups = `{
	"log": {"disabled": true},
	"outbounds": [
		{"type":"selector","tag":"select","outbounds":["lowest","balance","a","b"],"default":"b"},
		{"type":"selector","tag":"lowest","outbounds":["a","b"],"default":"a"},
		{"type":"selector","tag":"balance","outbounds":["b","a"],"default":"b"},
		{"type":"socks","tag":"a","server":"127.0.0.1","server_port":1},
		{"type":"socks","tag":"b","server":"127.0.0.1","server_port":1}
	]
}`

// All groups shared one record per node, so each of them showed the node that
// the last one had selected.
func TestEveryGroupShowsItsOwnSelection(t *testing.T) {
	freshCore(t)
	run(t, groups)
	selected := func(onlySelected bool) map[string][]string {
		selected := map[string][]string{}
		for _, group := range static.GetAllProxiesInfo(nil, onlySelected).Items {
			for _, item := range group.Items {
				if item.IsSelected {
					selected[group.Tag] = append(selected[group.Tag], item.Tag)
				}
			}
		}
		return selected
	}
	want := map[string][]string{"select": {"b"}, "lowest": {"a"}, "balance": {"b"}}
	require.Equal(t, want, selected(false))
	require.Equal(t, want, selected(true))
}

// The app reads this every second. For the first megabyte every reading opened
// the database, which writes to the flash.
func TestStatusReadsTheProfileNameOnce(t *testing.T) {
	freshCore(t)
	run(t, groups)
	store := func(name string) {
		require.NoError(t, saveLastStartRequest(&StartRequest{ConfigPath: "x", ConfigName: name}))
	}
	store("first")
	status := static.readStatus(nil)
	require.Equal(t, "first", status.CurrentProfile)
	store("second")
	require.Equal(t, "first", static.readStatus(status).CurrentProfile)
	require.Equal(t, "second", static.readStatus(nil).CurrentProfile)
}

// Reading a profile has nothing to do with the tunnel that is up meanwhile.
func TestAPanicWhileParsingLeavesTheTunnelUp(t *testing.T) {
	freshCore(t)
	run(t, groups)
	static.CoreState = CoreStates_STARTED
	started := time.Now()
	_, err := Parse(libbox.BaseContext(nil), nil)
	require.ErrorContains(t, err, "panic")
	_, err = GenerateConfig(libbox.BaseContext(nil), nil)
	require.ErrorContains(t, err, "panic")
	require.Less(t, time.Since(started), time.Second)
	require.Equal(t, CoreStates_STARTED, static.CoreState)
	require.NotNil(t, static.Box())
}

func TestParseTellsWhatItLeftOut(t *testing.T) {
	freshCore(t)
	const node = `{"type":"socks","tag":"a","server":"192.0.2.1","server_port":1080}`
	profile := filepath.Join(t.TempDir(), "profile.json")
	parse := func(content string) (*ParseResponse, error) {
		return Parse(libbox.BaseContext(nil), &ParseRequest{Content: content, ConfigPath: profile})
	}
	response, err := parse(`{"outbounds":[` + node + `]}`)
	require.NoError(t, err)
	require.Equal(t, hcommon.ResponseCode_OK, response.ResponseCode)
	require.Empty(t, response.Message)

	response, err = parse(`{"outbounds":[{"type":"teleport","tag":"x"},` + node + `,{"type":"socks","tag":"y","detour":"gone","server":"192.0.2.1","server_port":1}]}`)
	require.NoError(t, err)
	require.Equal(t, hcommon.ResponseCode_OK, response.ResponseCode)
	left := strings.Split(response.Message, "\n")
	require.Len(t, left, 2)
	require.Contains(t, left[0], "x: ")
	require.Contains(t, left[1], "y: ")

	stored, err := os.ReadFile(profile)
	require.NoError(t, err)
	require.Contains(t, string(stored), `"tag": "a"`)
	response, err = parse(`{"outbounds":[{"type":"teleport","tag":"x"}]}`)
	require.ErrorContains(t, err, "teleport")
	require.Equal(t, hcommon.ResponseCode_FAILED, response.ResponseCode)
	kept, err := os.ReadFile(profile)
	require.NoError(t, err)
	require.Equal(t, stored, kept, "a profile that cannot be used does not replace one that can")
}

func TestSettingsThatCannotBeReadChangeNothing(t *testing.T) {
	freshCore(t)
	change := func(content string) error {
		_, err := ChangeHiddifySettings(&ChangeHiddifySettingsRequest{HiddifySettingsJson: content}, true)
		return err
	}
	stored := func() any {
		settings, err := db.GetTable[hcommon.AppSettings]().Get("HiddifySettingsJson")
		require.NoError(t, err)
		return settings.Value
	}
	const good = `{"mtu":1234,"log-level":"error"}`
	require.NoError(t, change(good))
	require.EqualValues(t, 1234, static.HiddifyOptions.MTU)
	require.Equal(t, LogLevel_ERROR, static.logLevel)

	for _, bad := range []string{`{"mtu":1400,"log-level":7}`, `{"mtu":1400`, `{"mtu":1400,"warp":{"wireguard-config":"{"}}`} {
		require.Error(t, change(bad), bad)
		require.EqualValues(t, 1234, static.HiddifyOptions.MTU, bad)
		require.Equal(t, LogLevel_ERROR, static.logLevel, bad)
		require.Equal(t, good, stored(), bad)
	}

	static.HiddifyOptions = nil // the first ones after the start of the app
	require.Error(t, change(`{"mtu":`))
	require.NotNil(t, static.HiddifyOptions)
}

// A server that could not listen counted as started. The app then waited for a
// server that was not there until it was restarted.
func TestServerThatCouldNotListenCanBeStartedAgain(t *testing.T) {
	freshCore(t)
	_, err := StartGrpcServerByMode("192.0.2.1:17078", SetupMode_GRPC_NORMAL_INSECURE)
	require.Error(t, err)

	taken, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address := taken.Addr().String()
	_, err = StartGrpcServerByMode(address, SetupMode_GRPC_NORMAL_INSECURE)
	require.Error(t, err)
	taken.Close()

	_, err = StartGrpcServerByMode(address, SetupMode_GRPC_NORMAL_INSECURE)
	require.NoError(t, err)
	client, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithNoProxy())
	require.NoError(t, err)
	defer client.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, err = NewCoreClient(client).GetSystemInfo(ctx, new(hcommon.Empty))
	require.NoError(t, err)
	_, err = StartGrpcServerByMode(address, SetupMode_GRPC_NORMAL_INSECURE)
	require.NoError(t, err, "it is there already")
	require.Empty(t, GetGrpcServerPublicKey())
}

// A panic in one call ended the process, and with it the tunnel.
func TestAPanicInACallFailsThatCall(t *testing.T) {
	freshCore(t)
	_, err := recoverUnary(t.Context(), nil, &grpc.UnaryServerInfo{FullMethod: "/one"}, func(context.Context, any) (any, error) {
		panic("no")
	})
	require.ErrorContains(t, err, "/one panic: no")
	err = recoverStream(nil, nil, &grpc.StreamServerInfo{FullMethod: "/many"}, func(any, grpc.ServerStream) error {
		panic("no")
	})
	require.ErrorContains(t, err, "/many panic: no")
	response, err := recoverUnary(t.Context(), "question", new(grpc.UnaryServerInfo), func(_ context.Context, request any) (any, error) {
		return request, io.EOF
	})
	require.Equal(t, "question", response)
	require.True(t, errors.Is(err, io.EOF))
}

// Android tells the core when the device wakes up, but not when it falls
// asleep. The core did not take the first for anything new.
func TestWakingUpTestsTheNodesThatFailed(t *testing.T) {
	freshCore(t)
	var tests atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tests.Add(1) == 1 {
			http.Error(w, "asleep", http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		reader := bufio.NewReader(conn)
		for {
			if _, err = http.ReadRequest(reader); err != nil {
				return
			}
			io.WriteString(conn, "HTTP/1.1 204 No Content\r\n\r\n")
		}
	}))
	defer proxy.Close()
	run(t, fmt.Sprintf(`{
		"log": {"disabled": true},
		"outbounds": [
			{"type":"selector","tag":"select","outbounds":["n"]},
			{"type":"http","tag":"n","server":"127.0.0.1","server_port":%d}
		],
		"experimental": {"monitoring": {"urls": ["http://test/generate_204"], "interval": "10m", "debounce_window": "10ms"}}
	}`, proxy.Listener.Addr().(*net.TCPAddr).Port))
	require.Eventually(t, func() bool { return tests.Load() == 1 }, 5*time.Second, 5*time.Millisecond)
	time.Sleep(200 * time.Millisecond)
	require.EqualValues(t, 1, tests.Load())
	Wake()
	require.Eventually(t, func() bool { return tests.Load() >= 2 }, 1500*time.Millisecond, 5*time.Millisecond, "the core tests it by itself only after three seconds")
}

func TestPingWithoutAnAnswer(t *testing.T) {
	instance := &HiddifyInstance{ListenPort: 1}
	for count := range 4 {
		_, err := instance.PingAverage("http://127.0.0.1:1", count)
		require.Error(t, err)
	}
}

// With the log level at "debug" each line of sing-box went to the app and from
// there back into the log of sing-box, as a new line, for ever. The core never
// got past its start, and took the memory and the disk of the phone with it.
func TestALogLineIsWrittenOnce(t *testing.T) {
	for _, level := range []string{"trace", "debug", "info", "warn"} {
		t.Run(level, func(t *testing.T) {
			freshCore(t)
			previous := log.StdLogger()
			t.Cleanup(func() { log.SetStdLogger(previous) })
			app := newReader[LogMessage](t)
			go new(CoreService).LogListener(&LogRequest{Level: LogLevel_DEBUG}, app)
			time.Sleep(50 * time.Millisecond)
			static.debug = true // the app's own debug mode
			_, err := ChangeHiddifySettings(&ChangeHiddifySettingsRequest{HiddifySettingsJson: `{"log-level":"` + level + `"}`}, false)
			require.NoError(t, err)

			run(t, `{"log":{"level":"`+level+`","output":"data/box.log","timestamp":true},"outbounds":[{"type":"direct","tag":"direct"}]}`)
			log.Debug("a detail of sing-box")
			log.Warn("a warning of sing-box")
			Log(LogLevel_DEBUG, LogType_CORE, "a detail of our own")
			Log(LogLevel_WARNING, LogType_CONFIG, "a warning of our own")

			content, err := os.ReadFile("data/box.log")
			require.NoError(t, err)
			require.Less(t, len(content), 20000)
			var heard strings.Builder
			for _, line := range app.all() {
				heard.WriteString(line.Message + "\n")
			}
			details := 0
			if level == "trace" || level == "debug" {
				details = 1
			}
			for text, times := range map[string][2]int{
				"a detail of sing-box":  {details, details},
				"a warning of sing-box": {1, details}, // sing-box tells us no level, so it counts as a detail
				"a detail of our own":   {details, details},
				"a warning of our own":  {1, 1},
			} {
				require.Equal(t, times[0], strings.Count(string(content), text), "%s in the file", text)
				require.Equal(t, times[1], strings.Count(heard.String(), text), "%s in the app", text)
			}
		})
	}
}

// The app opens its own server in the process in which a session may be running
// already, one that Android started after a restart of the phone. It waited for
// ever then, at its logo.
func TestTheAppCanJoinADebugSession(t *testing.T) {
	freshCore(t)
	previous := log.StdLogger()
	t.Cleanup(func() { log.SetStdLogger(previous) })
	_, err := ChangeHiddifySettings(&ChangeHiddifySettingsRequest{HiddifySettingsJson: `{"log-level":"debug"}`}, true)
	require.NoError(t, err)
	run(t, `{"log":{"level":"debug","output":"data/box.log"},"outbounds":[{"type":"direct","tag":"direct"}]}`)
	directory, err := os.Getwd()
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() {
		done <- Setup(&SetupRequest{
			BasePath: directory, WorkingDir: directory, TempDir: directory,
			Listen: "127.0.0.1:0", Mode: SetupMode_GRPC_NORMAL_INSECURE,
		}, nil)
	}()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(20 * time.Second):
		t.Fatal("the app is still waiting for the core")
	}
}

func TestTheLogFileStaysSmall(t *testing.T) {
	freshCore(t)
	file, err := os.OpenFile("data/box.log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	require.NoError(t, err)
	defer file.Close()
	size := func() int64 {
		info, err := os.Stat("data/box.log")
		require.NoError(t, err)
		return info.Size()
	}
	keeper := newLogKeeper(context.Background(), &option.LogOptions{Output: "data/box.log"})
	keeper.begin(1000, 10*time.Millisecond)
	line := strings.Repeat("x", 99) + "\n"
	for range 5 {
		file.WriteString(line)
	}
	time.Sleep(50 * time.Millisecond)
	require.EqualValues(t, 500, size(), "a small one is left alone")
	for range 20 {
		file.WriteString(line)
	}
	require.Eventually(t, func() bool { return size() == 0 }, 5*time.Second, 5*time.Millisecond)
	file.WriteString("the next line\n")
	content, err := os.ReadFile("data/box.log")
	require.NoError(t, err)
	require.Equal(t, "the next line\n", string(content))

	require.NoError(t, keeper.end())
	for range 20 {
		file.WriteString(line)
	}
	time.Sleep(50 * time.Millisecond)
	require.Greater(t, size(), int64(1000), "after the session it is nobody's")

	for _, elsewhere := range []*option.LogOptions{nil, {}, {Output: "stderr"}, {Output: "data/box.log", Disabled: true}} {
		require.Empty(t, newLogKeeper(context.Background(), elsewhere).path)
	}
}

func TestTheLogIsKeptSmallAsLongAsTheCoreRuns(t *testing.T) {
	freshCore(t)
	ctx := libbox.BaseContext(nil)
	scope := adapter.NewScope(ctx, log.StdLogger())
	keeper := newLogKeeper(ctx, &option.LogOptions{Output: "data/box.log"})
	require.True(t, strings.HasSuffix(keeper.path, "data/box.log"), keeper.path)
	require.NoError(t, scope.Start("keeper", keeper, adapter.StartStateInitialize))
	require.NotNil(t, keeper.cancel)
	require.NoError(t, scope.Close())
	require.Nil(t, keeper.cancel)
}
