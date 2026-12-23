package config

import (
	context "context"
	"errors"
	"fmt"
	"strings"

	"github.com/sagernet/sing-box/experimental/libbox"
	"github.com/sagernet/sing-box/option"
)

type ReadOptions struct {
	Path    string
	Content string
	Options *option.Options

	// Skipped is where ParseConfig and BuildConfig list the nodes they had to
	// leave out, with the reason.
	Skipped []string
}

func (o *ReadOptions) skip(node string, err error) {
	o.Skipped = append(o.Skipped, fmt.Sprint(node, ": ", err))
}

// explain adds to an error what became of the nodes.
func (o *ReadOptions) explain(err error) error {
	if len(o.Skipped) == 0 {
		return err
	}
	return fmt.Errorf("%w (left out: %s)", err, strings.Join(o.Skipped, "; "))
}

func ReadSingOptions(ctx context.Context, opt *ReadOptions) (*option.Options, error) {
	if opt.Options != nil {
		return opt.Options, nil
	}
	content, err := ReadContent(ctx, opt)
	if err != nil {
		return nil, err
	}
	var options option.Options
	err = options.UnmarshalJSONContext(ctx, content)
	return &options, err
}

// readProfile reads what ParseConfig has stored. That may have been an earlier
// version, which knew nodes this one does not.
func readProfile(ctx context.Context, hopts *HiddifyOptions, opt *ReadOptions) (options *option.Options, err error) {
	opt.Skipped = nil
	if opt.Options != nil || hopts.EnableFullConfig {
		options, err = ReadSingOptions(ctx, opt)
	} else {
		var content []byte
		if content, err = ReadContent(ctx, opt); err == nil {
			options, err = readNodes(ctx, content, opt.skip)
		}
	}
	if err == nil {
		err = tidy(options, opt.skip)
	}
	if err == nil && countNodes(options) == 0 {
		err = errors.New("the profile has no usable node")
	}
	if err != nil {
		return nil, opt.explain(err)
	}
	return options, nil
}

func BuildConfigJson(ctx context.Context, configOpt *HiddifyOptions, input *ReadOptions) ([]byte, error) {
	options, err := BuildConfig(ctx, configOpt, input)
	if err != nil {
		return nil, err
	}
	if err := libbox.CheckConfigOptions(options); err != nil {
		return nil, err
	}

	return options.MarshalJSONContext(ctx)

}
func ParseBuildConfigBytes(ctx context.Context, hopts *HiddifyOptions, input *ReadOptions) ([]byte, error) {

	options, err := ParseBuildConfig(ctx, hopts, input)
	if err != nil {
		return nil, err
	}
	return options.MarshalJSONContext(ctx)
}
func ParseBuildConfig(ctx context.Context, hopts *HiddifyOptions, input *ReadOptions) (*option.Options, error) {
	options := input.Options
	if options == nil {
		var err error
		options, err = ParseConfig(ctx, input, false, hopts, false)
		if err != nil {
			return nil, err
		}

	}
	return BuildConfig(ctx, hopts, &ReadOptions{Options: options})
}
