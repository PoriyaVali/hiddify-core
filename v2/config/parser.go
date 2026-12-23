package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/hiddify/ray2sing/ray2sing"
	"github.com/sagernet/sing-box/option"
	SJ "github.com/sagernet/sing/common/json"
	"github.com/xmdhs/clash2singbox/convert"
	"github.com/xmdhs/clash2singbox/model/clash"
	"gopkg.in/yaml.v3"
)

func ReadContent(ctx context.Context, opt *ReadOptions) ([]byte, error) {
	if opt.Content == "" {
		contentBytes, err := os.ReadFile(opt.Path)
		if err != nil {
			return nil, err
		}
		opt.Content = string(contentBytes)
	}
	return []byte(opt.Content), nil
}

// ParseConfig turns a profile (sing-box JSON, links, or Clash YAML) into
// sing-box options. Nodes that cannot be used are left out and listed in
// opt.Skipped; the profile is refused only if that leaves none.
func ParseConfig(ctx context.Context, opt *ReadOptions, debug bool, configOpt *HiddifyOptions, fullConfig bool) (*option.Options, error) {
	content, err := ReadContent(ctx, opt)
	if err != nil {
		return nil, err
	}
	opt.Skipped = nil
	options, err := parseConfigContent(ctx, content, debug, nil, false, opt.skip)
	if err == nil && len(opt.Skipped) > 0 && countNodes(options) == 0 {
		err = errors.New("no usable node")
	}
	if err != nil {
		return nil, opt.explain(err)
	}
	return options, nil
}

func ParseConfigBytes(ctx context.Context, opt *ReadOptions, debug bool, configOpt *HiddifyOptions, fullConfig bool) ([]byte, error) {

	options, err := ParseConfig(ctx, opt, debug, configOpt, fullConfig)
	if err != nil {
		return nil, err
	}

	return options.MarshalJSONContext(ctx)

}

func parseConfigContent(ctx context.Context, content []byte, debug bool, configOpt *HiddifyOptions, fullConfig bool, skip skipFunc) (*option.Options, error) {
	if configOpt == nil {
		configOpt = DefaultHiddifyOptions()
	}

	var document json.RawMessage
	err := json.NewDecoder(SJ.NewCommentFilter(bytes.NewReader(content))).Decode(&document)
	if err == nil && (document[0] == '{' || document[0] == '[') { // and not the first digits of a Base64 text
		fmt.Printf("Convert using json\n")
		var options *option.Options
		if fullConfig || configOpt.EnableFullConfig {
			options = new(option.Options)
			err = options.UnmarshalJSONContext(ctx, document)
		} else {
			options, err = readNodes(ctx, document, skip)
		}
		if err != nil {
			return nil, fmt.Errorf("[SingboxParser] %w", err)
		}
		return patchConfigOptions(ctx, options, "SingboxParser", configOpt, skip)
	}

	v2ray, err := ray2sing.Ray2SingboxOptions(ctx, string(content), configOpt.UseXrayCoreWhenPossible)

	if err == nil {
		return patchConfigOptions(ctx, v2ray, "V2rayParser", configOpt, skip)
	}
	fmt.Printf("Convert using clash\n")
	clashObj := clash.Clash{}
	if err := yaml.Unmarshal(content, &clashObj); err == nil && clashObj.Proxies != nil {
		if len(clashObj.Proxies) == 0 {
			return nil, fmt.Errorf("[ClashParser] no outbounds found")
		}
		// The error names the nodes that could not be converted, the others
		// are there all the same.
		converted, err := convert.Clash2sing(clashObj)
		if err != nil {
			skip("clash", err)
		}
		document, err = json.Marshal(map[string]any{"outbounds": converted})
		if err != nil {
			return nil, fmt.Errorf("[ClashParser] converting clash to sing-box error: %w", err)
		}
		options, err := readNodes(ctx, document, skip)
		if err != nil {
			return nil, fmt.Errorf("[ClashParser] %w", err)
		}
		return patchConfigOptions(ctx, options, "ClashParser", configOpt, skip)
	}

	return nil, fmt.Errorf("unable to determine config format")
}

func patchConfigOptions(ctx context.Context, options *option.Options, name string, configOpt *HiddifyOptions, skip skipFunc) (*option.Options, error) {
	for i := range options.Endpoints {
		if err := patchWarp(&options.Endpoints[i], configOpt, false, nil); err != nil {
			return nil, fmt.Errorf("[Warp] patch warp error: %w", err)
		}
	}
	if err := tidy(options, skip); err != nil {
		return nil, fmt.Errorf("[%s] invalid sing-box config: %w", name, err)
	}
	return options, nil
}
