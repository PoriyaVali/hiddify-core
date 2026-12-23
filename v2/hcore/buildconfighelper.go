package hcore

import (
	"context"
	"encoding/json"
	"os"
	"strings"

	"github.com/hiddify/hiddify-core/v2/config"
	"github.com/hiddify/hiddify-core/v2/db"
	hcommon "github.com/hiddify/hiddify-core/v2/hcommon"
	hutils "github.com/hiddify/hiddify-core/v2/hutils"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/experimental/libbox"
	"github.com/sagernet/sing-box/option"
)

func BuildConfigJson(ctx context.Context, in *StartRequest) (string, error) {
	Log(LogLevel_DEBUG, LogType_CORE, "Stating Service ")

	parsedContent, err := BuildConfig(ctx, in)
	if err != nil {
		return "", err
	}
	res, err := parsedContent.MarshalJSONContext(ctx)
	return string(res), err
}

func BuildConfig(ctx context.Context, in *StartRequest) (*option.Options, error) {
	Log(LogLevel_DEBUG, LogType_CORE, "Building Config...")

	readOpt := &config.ReadOptions{Content: in.ConfigContent, Path: in.ConfigPath}
	if !in.EnableRawConfig {
		// hcontent, err := json.MarshalIndent(static.HiddifyOptions, "", " ")
		// if err != nil {
		// 	return nil, err
		// }

		// Log(LogLevel_DEBUG, LogType_CORE, "Building config ", string(hcontent))
		// Log(LogLevel_DEBUG, LogType_CORE, "Building config ")
		options, err := config.BuildConfig(ctx, static.HiddifyOptions, readOpt)
		logSkipped(readOpt)
		return options, err
	}
	return config.ReadSingOptions(ctx, readOpt)

}

func (s *CoreService) Parse(ctx context.Context, in *ParseRequest) (*ParseResponse, error) {
	return Parse(libbox.FromContext(ctx, nil), in)
}

// logSkipped tells why there are fewer nodes than the user expects.
func logSkipped(opt *config.ReadOptions) {
	for _, node := range opt.Skipped {
		Log(LogLevel_WARNING, LogType_CONFIG, "left out ", node)
	}
}

func Parse(ctx context.Context, in *ParseRequest) (response *ParseResponse, err error) {
	defer recovered("parse", &err)

	path := in.TempPath
	if path == "" {
		path = in.ConfigPath
	}

	readOpt := &config.ReadOptions{Content: in.Content, Path: path}
	config, err := config.ParseConfigBytes(ctx, readOpt, true, static.HiddifyOptions, false)
	logSkipped(readOpt)
	if err != nil {
		return &ParseResponse{
			ResponseCode: hcommon.ResponseCode_FAILED,
			Message:      err.Error(),
		}, err
	}
	if in.ConfigPath != "" {
		err = os.WriteFile(in.ConfigPath, config, 0o644)
		if err != nil {
			return &ParseResponse{
				ResponseCode: hcommon.ResponseCode_FAILED,
				Message:      err.Error(),
			}, err
		}
	}
	return &ParseResponse{
		ResponseCode: hcommon.ResponseCode_OK,
		Content:      string(config),
		Message:      strings.Join(readOpt.Skipped, "\n"),
	}, nil
}

func (s *CoreService) ChangeHiddifySettings(ctx context.Context, in *ChangeHiddifySettingsRequest) (*CoreInfoResponse, error) {
	return ChangeHiddifySettings(in, true)
}

func ChangeHiddifySettings(in *ChangeHiddifySettingsRequest, insert bool) (*CoreInfoResponse, error) {
	// Settings that cannot be read change nothing. They were stored all the
	// same, and the core ran with its defaults from then on.
	options, err := readHiddifySettings(in.HiddifySettingsJson)
	if err != nil {
		if static.HiddifyOptions != nil {
			return nil, err
		}
		options = config.DefaultHiddifyOptions()
	}
	static.HiddifyOptions = options
	defer func() {
		switch static.HiddifyOptions.LogLevel {
		case "debug":
			static.logLevel = LogLevel_DEBUG
		case "info":
			static.logLevel = LogLevel_INFO
		case "warn":
			static.logLevel = LogLevel_WARNING
		case "error":
			static.logLevel = LogLevel_ERROR
		case "fatal":
			static.logLevel = LogLevel_FATAL
		case "trace":
			static.logLevel = LogLevel_TRACE
		default:
			static.logLevel = LogLevel_INFO
		}
		static.debug = static.debug || static.logLevel <= LogLevel_DEBUG
	}()

	if err != nil {
		return nil, err
	}
	if insert && in.HiddifySettingsJson != "" {
		settings := db.GetTable[hcommon.AppSettings]()
		settings.UpdateInsert(&hcommon.AppSettings{
			Id:    "HiddifySettingsJson",
			Value: in.HiddifySettingsJson,
		})
	}
	return &CoreInfoResponse{}, nil
}

func readHiddifySettings(content string) (*config.HiddifyOptions, error) {
	options := config.DefaultHiddifyOptions()
	if content == "" {
		return options, nil
	}
	if err := json.Unmarshal([]byte(content), options); err != nil {
		return nil, err
	}
	for _, warp := range []*config.WarpOptions{&options.Warp, &options.Warp2} {
		if warp.WireguardConfigStr != "" {
			if err := json.Unmarshal([]byte(warp.WireguardConfigStr), &warp.WireguardConfig); err != nil {
				return nil, err
			}
		}
	}
	return options, nil
}

func (s *CoreService) GenerateConfig(ctx context.Context, in *GenerateConfigRequest) (*GenerateConfigResponse, error) {
	return GenerateConfig(libbox.FromContext(ctx, nil), in)
}

func GenerateConfig(ctx context.Context, in *GenerateConfigRequest) (response *GenerateConfigResponse, err error) {
	defer recovered("generateConfig", &err)
	if static.HiddifyOptions == nil {
		static.HiddifyOptions = config.DefaultHiddifyOptions()
	}
	config, err := config.ParseBuildConfigBytes(ctx, static.HiddifyOptions, &config.ReadOptions{Path: in.Path})
	if err != nil {
		return nil, err
	}

	return &GenerateConfigResponse{
		ConfigContent: string(config),
	}, nil
}

func removeTunnelIfNeeded(options *option.Options) (tuninb *option.TunInboundOptions) {
	if hutils.TunAllowed() {
		return nil
	}

	// Create a new slice to hold the remaining inbounds
	newInbounds := make([]option.Inbound, 0, len(options.Inbounds))

	for _, inb := range options.Inbounds {
		if inb.Type == C.TypeTun {
			if d, ok := inb.Options.(option.TunInboundOptions); ok {
				tuninb = &d
			}

		} else {
			newInbounds = append(newInbounds, inb)
		}
	}

	options.Inbounds = newInbounds
	return tuninb
}
