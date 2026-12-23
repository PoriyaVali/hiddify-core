package config

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"

	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/experimental/libbox"
	"github.com/sagernet/sing-box/option"
	E "github.com/sagernet/sing/common/exceptions"
	SJ "github.com/sagernet/sing/common/json"
	"github.com/sagernet/sing/service"
)

// A profile is a list of nodes from somebody else: written for another version
// or another client, edited by hand, pasted from a chat. sing-box refuses all
// of it because of one node it does not like. This file leaves that node out.

// skipFunc is told about every node that is left out, and why.
type skipFunc func(node string, err error)

// readNodes reads a sing-box profile, a list of nodes or a single node, one
// node at a time.
func readNodes(ctx context.Context, content []byte, skip skipFunc) (*option.Options, error) {
	var profile struct {
		Outbounds []json.RawMessage `json:"outbounds"`
		Endpoints []json.RawMessage `json:"endpoints"`
	}
	switch content = bytes.TrimSpace(content); {
	case bytes.HasPrefix(content, []byte("{")):
		if err := json.Unmarshal(content, &profile); err != nil {
			return nil, err
		}
		if profile.Outbounds == nil && profile.Endpoints == nil {
			profile.Outbounds = []json.RawMessage{content}
		}
	case bytes.HasPrefix(content, []byte("[")):
		if err := json.Unmarshal(content, &profile.Outbounds); err != nil {
			return nil, err
		}
		if len(profile.Outbounds) == 0 {
			return nil, E.New("an empty list")
		}
	default:
		return nil, E.New("neither a profile nor a node")
	}

	options := new(option.Options)
	endpointTypes := service.FromContext[option.EndpointOptionsRegistry](ctx)
	for i, node := range profile.Outbounds {
		var kind struct {
			Type string `json:"type"`
		}
		json.Unmarshal(node, &kind)
		if endpointTypes != nil {
			// Newer versions keep these in a list of their own.
			if _, isEndpoint := endpointTypes.CreateOptions(kind.Type); isEndpoint {
				profile.Endpoints = append(profile.Endpoints, node)
				continue
			}
		}
		outbound, err := SJ.UnmarshalExtendedContext[option.Outbound](ctx, node)
		if err != nil {
			skip(nodeName(node, i), err)
			continue
		}
		options.Outbounds = append(options.Outbounds, outbound)
	}
	for i, node := range profile.Endpoints {
		endpoint, err := SJ.UnmarshalExtendedContext[option.Endpoint](ctx, node)
		if err != nil {
			skip(nodeName(node, i), err)
			continue
		}
		options.Endpoints = append(options.Endpoints, endpoint)
	}
	return options, nil
}

// nodeName is what the user can recognise a node by that could not be read.
func nodeName(node json.RawMessage, index int) string {
	var name struct {
		Tag string `json:"tag"`
	}
	if json.Unmarshal(node, &name); name.Tag == "" {
		return fmt.Sprint("node ", index+1)
	}
	return name.Tag
}

// tidy makes the nodes of a profile fit for a core of our own: with names that
// do not clash, without references to what is not taken over from the profile,
// and without the nodes that would keep the core from starting.
//
// An outbound that cannot be created is none of these. The sing-box fork puts a
// placeholder there that shows the reason to the user (adapter/outbound).
func tidy(options *option.Options, skip skipFunc) error {
	taken := make(map[string]bool)
	for _, tag := range PredefinedOutboundTags {
		taken[tag] = true
	}
	rename := func(tag *string, kind string) {
		if *tag == "" {
			*tag = kind
		}
		unique := *tag
		for i := 2; taken[unique]; i++ {
			unique = fmt.Sprint(*tag, " § ", i) // the app shows what is before the sign
		}
		taken[unique] = true
		*tag = unique
	}
	for i := range options.Outbounds {
		if node := &options.Outbounds[i]; isNode(node) {
			rename(&node.Tag, node.Type)
			forgetResolver(node.Options)
		}
	}
	for i := range options.Endpoints {
		node := &options.Endpoints[i]
		rename(&node.Tag, node.Type)
		forgetResolver(node.Options)
	}

	leaveOutLost(options, skip)
	err := check(options)
	if err != nil && len(options.Endpoints) > 0 {
		options.Endpoints = slices.DeleteFunc(options.Endpoints, func(node option.Endpoint) bool {
			err := checkAlone(node)
			if err != nil {
				skip(node.Tag, err)
			}
			return err != nil
		})
		leaveOutLost(options, skip)
		err = check(options)
	}
	return err
}

// check creates the nodes the way the core will. It does not start them.
func check(options *option.Options) error {
	probe := option.Options{Endpoints: options.Endpoints}
	for _, tag := range []string{OutboundDirectTag, OutboundDirectFragmentTag} {
		probe.Outbounds = append(probe.Outbounds, option.Outbound{Type: C.TypeDirect, Tag: tag, Options: new(option.DirectOutboundOptions)})
	}
	for i := range options.Outbounds {
		if node := &options.Outbounds[i]; isNode(node) {
			probe.Outbounds = append(probe.Outbounds, *node)
		}
	}
	return libbox.CheckConfigOptions(&probe)
}

// checkAlone tells whether the node itself is at fault.
func checkAlone(node option.Endpoint) error {
	if wrapper, isDialer := node.Options.(option.DialerOptionsWrapper); isDialer {
		dialer := wrapper.TakeDialerOptions()
		defer wrapper.ReplaceDialerOptions(dialer)
		dialer.Detour = ""
		wrapper.ReplaceDialerOptions(dialer)
	}
	return check(&option.Options{Endpoints: []option.Endpoint{node}})
}

// forgetResolver removes the reference to a DNS server of the profile. The
// core has its own, and does not start if a node asks for another one.
func forgetResolver(options any) {
	if wrapper, isDialer := options.(option.DialerOptionsWrapper); isDialer {
		dialer := wrapper.TakeDialerOptions()
		if dialer.DomainResolver != nil {
			dialer.DomainResolver = nil
			wrapper.ReplaceDialerOptions(dialer)
		}
	}
}

// leaveOutLost leaves out the nodes that connect through something the core
// will not have - a node that is left out, a group of the profile - or in a
// circle.
func leaveOutLost(options *option.Options, skip skipFunc) {
	detours := make(map[string]string)
	add := func(tag string, options any) {
		detours[tag] = ""
		if wrapper, isDialer := options.(option.DialerOptionsWrapper); isDialer {
			detours[tag] = wrapper.TakeDialerOptions().Detour
		}
	}
	for i := range options.Outbounds {
		if node := &options.Outbounds[i]; isNode(node) {
			add(node.Tag, node.Options)
		}
	}
	for _, node := range options.Endpoints {
		add(node.Tag, node.Options)
	}
	reached := map[string]bool{"": true, OutboundDirectTag: true, OutboundDirectFragmentTag: true}
	for progress := true; progress; {
		progress = false
		for tag, detour := range detours {
			if reached[detour] {
				reached[tag] = true
				delete(detours, tag)
				progress = true
			}
		}
	}

	isLost := func(tag string) bool {
		detour, isLost := detours[tag]
		if isLost {
			skip(tag, E.New("connects through ", detour, ", which is not there"))
		}
		return isLost
	}
	options.Outbounds = slices.DeleteFunc(options.Outbounds, func(node option.Outbound) bool { return isNode(&node) && isLost(node.Tag) })
	options.Endpoints = slices.DeleteFunc(options.Endpoints, func(node option.Endpoint) bool { return isLost(node.Tag) })
}

// isNode tells the nodes of a profile from its groups and its ways past the
// proxy, which the builder replaces with its own.
func isNode(out *option.Outbound) bool {
	switch out.Type {
	case C.TypeSelector, C.TypeURLTest, C.TypeBalancer, C.TypeBlock, C.TypeDNS, C.TypeCustom:
		return false
	case C.TypeDirect: // a direct:// link is a node
		return !contains([]string{"direct", "bypass", "block"}, out.Tag) && !contains(PredefinedOutboundTags, out.Tag)
	}
	return true
}

func countNodes(options *option.Options) int {
	count := len(options.Endpoints)
	for i := range options.Outbounds {
		if isNode(&options.Outbounds[i]) {
			count++
		}
	}
	return count
}
