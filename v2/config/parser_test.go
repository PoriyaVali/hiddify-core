package config

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	box "github.com/sagernet/sing-box"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/experimental/libbox"
	"github.com/sagernet/sing-box/option"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	nodeA = `{"type":"socks","tag":"a","server":"192.0.2.1","server_port":1080}`
	nodeB = `{"type":"trojan","tag":"b","server":"b.example.com","server_port":443,"password":"p","tls":{"enabled":true,"server_name":"b.example.com"}}`
)

// importProfile does what the app does with a new profile: it has the core parse
// it, stores the answer, and later hands that to the core to start with. It
// returns the nodes the running core has, in the order the user sees.
func importProfile(t *testing.T, content string) (nodes []string, err error) {
	t.Helper()
	ctx := libbox.BaseContext(nil)
	stored, err := ParseConfigBytes(ctx, &ReadOptions{Content: content}, false, nil, false)
	if err != nil {
		return nil, err
	}
	return startProfile(t, ctx, string(stored), testOptions())
}

func testOptions() *HiddifyOptions {
	hopts := DefaultHiddifyOptions()
	hopts.EnableClashApi = false
	hopts.LogFile = ""
	hopts.MixedPort, hopts.TProxyPort, hopts.RedirectPort, hopts.DirectPort = 0, 0, 0, 0
	return hopts
}

func startProfile(t *testing.T, ctx context.Context, stored string, hopts *HiddifyOptions) ([]string, error) {
	t.Helper()
	built, err := BuildConfig(ctx, hopts, &ReadOptions{Content: stored})
	if err != nil {
		return nil, err
	}
	core, err := box.New(box.Options{Context: ctx, Options: *built})
	if err != nil {
		return nil, fmt.Errorf("create: %w", err)
	}
	defer core.Close()
	if err = core.Start(); err != nil {
		return nil, fmt.Errorf("start: %w", err)
	}
	return selectable(built), nil
}

// selectable lists what the user can choose from, without the automatic groups.
func selectable(options *option.Options) (nodes []string) {
	for _, outbound := range options.Outbounds {
		if outbound.Tag == OutboundSelectTag {
			for _, tag := range outbound.Options.(*option.SelectorOutboundOptions).Outbounds {
				if tag != OutboundURLTestTag && tag != OutboundRoundRobinTag {
					nodes = append(nodes, tag)
				}
			}
		}
	}
	return nodes
}

func outbounds(nodes ...string) string {
	return `{"outbounds":[` + strings.Join(nodes, ",") + `]}`
}

// A panel can send a node this version of the core does not know, and people
// paste lists of links from anywhere. One such node used to cost the user the
// whole profile: "invalid sing-box config: initialize outbound[7]: ...".
func TestOneBadNodeDoesNotTakeTheProfileWithIt(t *testing.T) {
	for _, tc := range []struct {
		name string
		bad  string
		want []string // nil: a and b
	}{
		{name: "none"},
		{name: "unknown type", bad: `{"type":"teleport","tag":"x","server":"192.0.2.9","server_port":1}`},
		{name: "unknown option", bad: `{"type":"socks","tag":"x","server":"192.0.2.9","server_port":1,"from_the_future":true}`},
		{name: "wrong type of value", bad: `{"type":"socks","tag":"x","server":"192.0.2.9","server_port":"https"}`},
		{name: "not a node", bad: `"x"`},
		// The user sees these, with the reason in place of the protocol.
		{name: "broken REALITY key", want: []string{"a", "x", "b"}, bad: `{"type":"vless","tag":"x","server":"192.0.2.9","server_port":443,"uuid":"bf000d23-0752-40b4-affe-68f7707a9661","tls":{"enabled":true,"server_name":"x.example.com","utls":{"enabled":true,"fingerprint":"chrome"},"reality":{"enabled":true,"public_key":"typo"}}}`},
		{name: "unknown cipher", want: []string{"a", "x", "b"}, bad: `{"type":"shadowsocks","tag":"x","server":"192.0.2.9","server_port":443,"method":"rot13","password":"p"}`},

		{name: "dials through a node that is not there", bad: `{"type":"socks","tag":"x","server":"192.0.2.9","server_port":1,"detour":"gone"}`},
		{name: "dials through a group of the profile", bad: `{"type":"selector","tag":"auto","outbounds":["a"]},{"type":"socks","tag":"x","server":"192.0.2.9","server_port":1,"detour":"auto"}`},
		{name: "dials through itself", bad: `{"type":"socks","tag":"x","server":"192.0.2.9","server_port":1,"detour":"x"}`},
		{
			name: "dials through a node that is refused",
			bad:  `{"type":"teleport","tag":"x"},{"type":"socks","tag":"y","server":"192.0.2.9","server_port":1,"detour":"x"}`,
		},

		// These are fine once they have a name of their own, or stop asking for
		// a DNS server of the profile: the core brings its own.
		{name: "a name that is taken", bad: `{"type":"socks","tag":"a","server":"192.0.2.9","server_port":1}`, want: []string{"a", "a", "b"}},
		{name: "no name", bad: `{"type":"socks","server":"192.0.2.9","server_port":1}`, want: []string{"a", "socks", "b"}},
		{name: "the name of a group", bad: `{"type":"socks","tag":"balance","server":"192.0.2.9","server_port":1}`, want: []string{"a", "balance", "b"}},
		{name: "the name of another group", bad: `{"type":"socks","tag":"select","server":"192.0.2.9","server_port":1}`, want: []string{"a", "select", "b"}},
		{name: "a DNS server of the profile", bad: `{"type":"socks","tag":"x","server":"x.example.com","server_port":1,"domain_resolver":"local"}`, want: []string{"a", "x", "b"}},
		{name: "a chain", bad: `{"type":"socks","tag":"x","server":"192.0.2.9","server_port":1,"detour":"b"}`, want: []string{"a", "x", "b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nodes := []string{nodeA, nodeB}
			if tc.bad != "" {
				nodes = []string{nodeA, tc.bad, nodeB}
			}
			if tc.want == nil {
				tc.want = []string{"a", "b"}
			}
			got, err := importProfile(t, outbounds(nodes...))
			require.NoError(t, err)
			for i, tag := range got {
				got[i] = strings.TrimSpace(strings.Split(tag, "§")[0]) // as the app shows it
			}
			require.Equal(t, tc.want, got)
		})
	}
}

func TestProfileOfBadNodesOnlySaysWhy(t *testing.T) {
	_, err := importProfile(t, outbounds(`{"type":"teleport","tag":"x"}`, `{"type":"shadowsocks","tag":"y","server":"192.0.2.9","server_port":443,"method":"rot13","password":"p"}`))
	require.ErrorContains(t, err, "teleport")
	require.ErrorContains(t, err, "rot13")
}

// An account that has run out can get a profile without a single node. The app
// has to be able to store it (it carries the account's data) and gets a clear
// answer when it is started.
func TestProfileWithoutNodes(t *testing.T) {
	ctx := libbox.BaseContext(nil)
	for _, content := range []string{
		`{"outbounds":[]}`,
		outbounds(`{"type":"direct","tag":"direct"}`),
		outbounds(`{"type":"selector","tag":"proxy","outbounds":["direct"]}`, `{"type":"direct","tag":"direct"}`),
	} {
		stored, err := ParseConfigBytes(ctx, &ReadOptions{Content: content}, false, nil, false)
		require.NoError(t, err, content)
		require.NotPanics(t, func() {
			_, err = BuildConfig(ctx, testOptions(), &ReadOptions{Content: string(stored)})
		}, content)
		require.ErrorContains(t, err, "no usable node", content)
	}
}

func TestEndpointsWithoutNamesStayApart(t *testing.T) {
	endpoint := func(tag, server string) string {
		return fmt.Sprintf(`{"type":"wireguard"%s,"address":["10.0.0.2/32"],"private_key":"cPXCrPOdoZiZqXZ/3pSCBQ7pHHk7tEEKQPSMbdcEMHs=","peers":[{"address":"%s","port":51820,"public_key":"kRSbVNEBTmyQnDuFKsGWh1LBIJBoOmMmiaGDSbeJvBw=","allowed_ips":["0.0.0.0/0"]}]}`, tag, server)
	}
	ctx := libbox.BaseContext(nil)
	for _, tag := range []string{"", `,"tag":"wg"`} {
		content := `{"endpoints":[` + endpoint(tag, "192.0.2.1") + `,` + endpoint(tag, "192.0.2.2") + `]}`
		options, err := ParseConfig(ctx, &ReadOptions{Content: content}, false, nil, false)
		require.NoError(t, err)
		require.Len(t, options.Endpoints, 2)
		var servers []string
		for _, endpoint := range options.Endpoints {
			servers = append(servers, endpoint.Options.(*option.WireGuardEndpointOptions).Peers[0].Address)
		}
		require.Equal(t, []string{"192.0.2.1", "192.0.2.2"}, servers)
		nodes, err := importProfile(t, content)
		require.NoError(t, err)
		require.Len(t, nodes, 2)
	}
}

// An endpoint that cannot be created has no placeholder; it stops the core.
func TestBadEndpoints(t *testing.T) {
	endpoint := func(tag, key, detour string) string {
		return fmt.Sprintf(`{"type":"wireguard","tag":"%s","detour":"%s","address":["10.0.0.2/32"],"private_key":"%s","peers":[{"address":"192.0.2.1","port":51820,"public_key":"kRSbVNEBTmyQnDuFKsGWh1LBIJBoOmMmiaGDSbeJvBw=","allowed_ips":["0.0.0.0/0"]}]}`, tag, detour, key)
	}
	const key = "cPXCrPOdoZiZqXZ/3pSCBQ7pHHk7tEEKQPSMbdcEMHs="
	opt := &ReadOptions{Content: `{"endpoints":[` + strings.Join([]string{
		endpoint("good", key, ""),
		endpoint("typo", "typo", ""),
		endpoint("chain", key, "good"),
		endpoint("lost", key, "typo"),
		`{"type":"wireguard","tag":"future","from_the_future":true}`,
	}, ",") + `],"outbounds":[{"type":"shadowsocks","tag":"x","server":"192.0.2.9","server_port":443,"method":"rot13","password":"p"}]}`}
	ctx := libbox.BaseContext(nil)
	options, err := ParseConfig(ctx, opt, false, nil, false)
	require.NoError(t, err)
	var tags []string
	for _, endpoint := range options.Endpoints {
		tags = append(tags, endpoint.Tag)
	}
	require.Equal(t, []string{"good", "chain"}, tags)
	require.Equal(t, "good", options.Endpoints[1].Options.(*option.WireGuardEndpointOptions).Detour)
	require.Len(t, opt.Skipped, 3)
	require.Contains(t, opt.Skipped[0], "future: ")
	require.Contains(t, opt.Skipped[1], "typo: ")
	require.Contains(t, opt.Skipped[2], "lost: ")
}

// A WARP node connects through an outbound that only the final configuration
// has. Every profile with such a node was refused because of that.
func TestWARPNodeCanBeImported(t *testing.T) {
	ctx := libbox.BaseContext(nil)
	stored, err := ParseConfigBytes(ctx, &ReadOptions{Content: `{"endpoints":[{"type":"warp","tag":"w","unique_identifier":"p1"}]}`}, false, nil, false)
	require.NoError(t, err)
	built, err := BuildConfig(ctx, testOptions(), &ReadOptions{Content: string(stored)})
	require.NoError(t, err)
	require.Equal(t, []string{"w"}, selectable(built))
	require.NoError(t, libbox.CheckConfigOptions(built))
}

// The core also takes a single node, and a plain list of nodes.
func TestNodesWithoutAProfileAroundThem(t *testing.T) {
	wireguard := `{"type":"wireguard","tag":"wg","address":["10.0.0.2/32"],"private_key":"cPXCrPOdoZiZqXZ/3pSCBQ7pHHk7tEEKQPSMbdcEMHs=","peers":[{"address":"192.0.2.3","port":51820,"public_key":"kRSbVNEBTmyQnDuFKsGWh1LBIJBoOmMmiaGDSbeJvBw=","allowed_ips":["0.0.0.0/0"]}]}`
	for content, want := range map[string][]string{
		nodeA:                                 {"a"},
		"[" + nodeA + "," + nodeB + "]":       {"a", "b"},
		wireguard:                             {"wg"},
		"[" + wireguard + "," + nodeA + "]":   {"a", "wg"},
		"// comment\n" + outbounds(nodeB):     {"b"},
		`[{"type":"teleport"},` + nodeA + "]": {"a"},
	} {
		got, err := importProfile(t, content)
		require.NoError(t, err, content)
		require.Equal(t, want, got, content)
	}
	for _, content := range []string{`5`, `null`, `[]`, `{}`, `[5]`, `"text"`} {
		_, err := importProfile(t, content)
		require.Error(t, err, content)
	}
}

func TestBadLinksAndClashNodes(t *testing.T) {
	got, err := importProfile(t, strings.Join([]string{
		"trojan://p@a.example.com:443?sni=a.example.com#a",
		"teleport://nowhere#x",
		"vless://bf000d23-0752-40b4-affe-68f7707a9661@x.example.com:443?security=reality&sni=x.example.com&fp=chrome&pbk=typo#x",
		"trojan://p@b.example.com:443?sni=b.example.com#b",
	}, "\n"))
	require.NoError(t, err)
	require.Len(t, got, 3) // the one with the broken key is shown with the reason

	// The converter added an outbound of a type that sing-box has dropped:
	// not one Clash profile could be imported.
	got, err = importProfile(t, "proxies: [{name: a, type: socks5, server: 192.0.2.1, port: 1080}]")
	require.NoError(t, err)
	require.Equal(t, []string{"a"}, got)

	got, err = importProfile(t, `
proxies:
  - {name: a, type: socks5, server: 192.0.2.1, port: 1080}
  - {name: x, type: mieru, server: 192.0.2.9, port: 1080}
  - {name: y, type: wireguard, server: 192.0.2.9, port: 1080, ip: 10.0.0.2, private-key: cPXCrPOdoZiZqXZ/3pSCBQ7pHHk7tEEKQPSMbdcEMHs=, public-key: kRSbVNEBTmyQnDuFKsGWh1LBIJBoOmMmiaGDSbeJvBw=}
  - {name: b, type: trojan, server: b.example.com, port: 443, password: p}
proxy-groups:
  - {name: all, type: select, proxies: [a, x, b]}
`)
	require.NoError(t, err)
	require.Equal(t, []string{"a", "b"}, got)
}

// A profile that an earlier version stored can hold a node the current core
// does not take any more. The tunnel has to start all the same: getting a new
// profile may need it.
func TestStoredProfileOfAnotherVersionStarts(t *testing.T) {
	for _, bad := range []string{
		`{"type":"teleport","tag":"x"}`,
		`{"type":"socks","tag":"x","server":"192.0.2.9","server_port":1,"from_the_past":true}`,
		`{"type":"shadowsocks","tag":"x","server":"192.0.2.9","server_port":443,"method":"rot13","password":"p"}`,
		`{"type":"socks","tag":"x","server":"192.0.2.9","server_port":1,"detour":"gone"}`,
		`{"type":"socks","tag":"x","server":"x.example.com","server_port":1,"domain_resolver":"local"}`,
	} {
		nodes, err := startProfile(t, libbox.BaseContext(nil), outbounds(nodeA, bad, nodeB), testOptions())
		require.NoError(t, err, bad)
		nodes = slices.DeleteFunc(nodes, func(tag string) bool { return tag == "x" })
		require.Equal(t, []string{"a", "b"}, nodes, bad)
	}
}

// The app finds the automatic groups by name: it tests "select", chooses
// "lowest" for a new profile, and remembers what the user selected. Nothing
// fails when one of these names changes; the app just stops finding them.
func TestGroupNamesTheAppDependsOn(t *testing.T) {
	require.Equal(t, "select", OutboundSelectTag)
	require.Equal(t, "lowest", OutboundURLTestTag)
	require.Equal(t, "balance", OutboundRoundRobinTag)

	build := func(edit func(*HiddifyOptions), nodes ...string) (groups map[string]string, selector *option.SelectorOutboundOptions, final string) {
		hopts := testOptions()
		hopts.BalancerStrategy = "round-robin" // what the app sends
		edit(hopts)
		built, err := BuildConfig(libbox.BaseContext(nil), hopts, &ReadOptions{Content: outbounds(nodes...)})
		require.NoError(t, err)
		groups = map[string]string{}
		for _, outbound := range built.Outbounds {
			switch options := outbound.Options.(type) {
			case *option.SelectorOutboundOptions:
				groups[outbound.Tag] = outbound.Type
				selector = options
			case *option.BalancerOutboundOptions:
				groups[outbound.Tag] = options.Strategy
				require.Equal(t, []string{"a", "b"}, options.Outbounds)
			}
		}
		return groups, selector, built.Route.Final
	}

	groups, selector, final := build(func(*HiddifyOptions) {}, nodeA, nodeB)
	require.Equal(t, map[string]string{"select": C.TypeSelector, "lowest": "lowest-delay", "balance": "round-robin"}, groups)
	require.Equal(t, []string{"lowest", "balance", "a", "b"}, selector.Outbounds)
	require.Equal(t, "balance", selector.Default)
	require.Equal(t, "select", final)

	groups, selector, final = build(func(hopts *HiddifyOptions) {
		hopts.Warp.EnableWarp, hopts.Warp.Mode = true, WarpOverProxy
	}, nodeA, nodeB)
	require.Equal(t, map[string]string{"select": C.TypeSelector, "lowest": "lowest-delay"}, groups)
	require.Equal(t, []string{"lowest", "a", "b"}, selector.Outbounds)
	require.Equal(t, "lowest", selector.Default)
	require.Equal(t, WARPConfigTag, final)

	groups, selector, final = build(func(*HiddifyOptions) {}, nodeA)
	require.Equal(t, map[string]string{"select": C.TypeSelector}, groups)
	require.Equal(t, []string{"a"}, selector.Outbounds)
	require.Equal(t, "select", final)
}

// With the disruption bypass on, the app puts its local SOCKS proxy into the
// stored profile and sends the nodes through it.
func TestNodesBehindByeDPI(t *testing.T) {
	through := func(node string) string {
		return strings.TrimSuffix(node, "}") + `,"detour":"byedpi-out §hide§"}`
	}
	byedpi := `{"type":"socks","tag":"byedpi-out §hide§","server":"127.0.0.1","server_port":1090,"version":"5","domain_strategy":"prefer_ipv4"}`
	opt := &ReadOptions{Content: outbounds(byedpi, through(nodeA), through(nodeB))}
	built, err := BuildConfig(libbox.BaseContext(nil), testOptions(), opt)
	require.NoError(t, err)
	require.Empty(t, opt.Skipped)
	require.Equal(t, []string{"a", "b"}, selectable(built))
	detours := map[string]string{}
	for _, outbound := range built.Outbounds {
		if wrapper, isDialer := outbound.Options.(option.DialerOptionsWrapper); isDialer {
			detours[outbound.Tag] = wrapper.TakeDialerOptions().Detour
		}
	}
	require.Equal(t, "byedpi-out §hide§", detours["a"])
	require.Equal(t, "byedpi-out §hide§", detours["b"])
	require.Contains(t, detours, "byedpi-out §hide§")

	ctx := libbox.BaseContext(nil)
	core, err := box.New(box.Options{Context: ctx, Options: *built})
	require.NoError(t, err)
	defer core.Close()
	for tag, kind := range map[string]string{"byedpi-out §hide§": C.TypeSOCKS, "a": C.TypeSOCKS, "b": C.TypeTrojan} {
		outbound, _ := core.Outbound().Outbound(tag)
		require.Equal(t, kind, outbound.Type(), "or it is a placeholder for a node that could not be created")
	}
}

// What the core runs with can be imported again; its groups are not nodes.
func TestTheCoresOwnConfigurationIsAProfile(t *testing.T) {
	ctx := libbox.BaseContext(nil)
	built, err := BuildConfig(ctx, testOptions(), &ReadOptions{Content: outbounds(nodeA, nodeB)})
	require.NoError(t, err)
	content, err := built.MarshalJSONContext(ctx)
	require.NoError(t, err)
	nodes, err := importProfile(t, string(content))
	require.NoError(t, err)
	require.Equal(t, []string{"a", "b"}, nodes)
}

// The first letters of a Base64 text can be digits, which are JSON as well.
func TestBase64ThatStartsWithADigit(t *testing.T) {
	links := "\u06f1\n" + "socks://192.0.2.1:1080#a\n"
	content := base64.StdEncoding.EncodeToString([]byte(links))
	require.Contains(t, "0123456789", content[:1])
	nodes, err := importProfile(t, content)
	require.NoError(t, err)
	require.Len(t, nodes, 1)
}

func TestABuildLeavesTheSettingsAlone(t *testing.T) {
	hopts := testOptions()
	hopts.ConnectionTestUrl = "http://test.example.invalid/generate_204"
	hopts.Warp.EnableWarp, hopts.Warp.Mode, hopts.MTU = true, ProxyOverWarp, 1000
	hopts.EnableTun = true
	before, err := json.Marshal(hopts)
	require.NoError(t, err)
	built, err := BuildConfig(libbox.BaseContext(nil), hopts, &ReadOptions{Content: outbounds(nodeA)})
	require.NoError(t, err)
	after, err := json.Marshal(hopts)
	require.NoError(t, err)
	require.Equal(t, string(before), string(after))
	require.EqualValues(t, 1340, built.Inbounds[0].Options.(*option.TunInboundOptions).MTU, "WARP needs it")
}

// Anybody on the device can reach the control API, web pages included. The app
// counts on it having a secret even when it sends none.
func TestTheControlAPIIsNeverOpen(t *testing.T) {
	for _, sent := range []string{"", "the app's own"} {
		hopts := testOptions()
		hopts.EnableClashApi, hopts.ClashApiSecret = true, sent
		built, err := BuildConfig(libbox.BaseContext(nil), hopts, &ReadOptions{Content: outbounds(nodeA)})
		require.NoError(t, err)
		secret := built.Experimental.ClashAPI.Secret
		if sent == "" {
			require.Len(t, secret, 16)
		} else {
			require.Equal(t, sent, secret)
		}
	}
}

// The app can test a profile while it connects with another one.
func TestTwoBuildsAtATime(t *testing.T) {
	var builds sync.WaitGroup
	for i := range 8 {
		builds.Go(func() {
			hopts := testOptions()
			hopts.Warp.EnableWarp, hopts.Warp.Mode = i%2 == 0, WarpOverProxy
			built, err := BuildConfig(libbox.BaseContext(nil), hopts, &ReadOptions{Content: outbounds(nodeA, nodeB)})
			if assert.NoError(t, err) {
				assert.Equal(t, mainDetour(hopts), built.Route.Final)
			}
		})
	}
	builds.Wait()
}

// Two nodes a few milliseconds apart are equally good. With a tolerance of one
// millisecond "lowest" went from one to the other with every test.
func TestGroupsDoNotChaseMilliseconds(t *testing.T) {
	built, err := BuildConfig(libbox.BaseContext(nil), testOptions(), &ReadOptions{Content: outbounds(nodeA, nodeB)})
	require.NoError(t, err)
	seen := 0
	for _, outbound := range built.Outbounds {
		if options, isBalancer := outbound.Options.(*option.BalancerOutboundOptions); isBalancer {
			seen++
			require.EqualValues(t, 50, options.Tolerance, outbound.Tag)
		}
	}
	require.Equal(t, 2, seen)
}

// A chained link marks the node that is meant to be used.
func TestMarkedNodeIsTheDefault(t *testing.T) {
	ctx := libbox.BaseContext(nil)
	hidden := `{"type":"socks","tag":"entry §hide§","server":"192.0.2.9","server_port":1}`
	marked := `{"type":"socks","tag":"exit §default§","server":"192.0.2.8","server_port":1,"detour":"entry §hide§"}`
	nodes, err := startProfile(t, ctx, outbounds(hidden, marked), testOptions())
	require.NoError(t, err)
	require.Equal(t, []string{"exit §default§"}, nodes)
}

// A WireGuard server that is given by name went to a random address of
// Cloudflare's WARP if the name could not be resolved within half a second, and
// so did every server with an address that starts with "10.".
func TestWireGuardServerStaysWhatItIs(t *testing.T) {
	for server, kept := range map[string]bool{
		"wg.example.invalid":         true,
		"10.20.30.40":                true,
		"mytelegram.example.invalid": true,
		"192.0.2.7":                  true,
		"auto":                       false, // means: find a WARP server
		"auto4":                      false,
		"auto6":                      false,
		"engage.cloudflareclient.com.example.invalid": true,
	} {
		content := fmt.Sprintf(`{"endpoints":[{"type":"wireguard","tag":"wg","address":["10.0.0.2/32"],"private_key":"cPXCrPOdoZiZqXZ/3pSCBQ7pHHk7tEEKQPSMbdcEMHs=","peers":[{"address":"%s","port":51820,"public_key":"kRSbVNEBTmyQnDuFKsGWh1LBIJBoOmMmiaGDSbeJvBw=","allowed_ips":["0.0.0.0/0"]}]}]}`, server)
		built, err := BuildConfig(libbox.BaseContext(nil), testOptions(), &ReadOptions{Content: content})
		require.NoError(t, err, server)
		require.Len(t, built.Endpoints, 1)
		peer := built.Endpoints[0].Options.(*option.WireGuardEndpointOptions).Peers[0]
		require.EqualValues(t, 51820, peer.Port)
		if kept {
			require.Equal(t, server, peer.Address)
		} else {
			require.NotEqual(t, server, peer.Address)
			require.Equal(t, server == "auto6", strings.Contains(peer.Address, ":"), "%s became %s", server, peer.Address)
		}
	}
}

// Changing the letters of the server name is what the option asks for, but with
// REALITY the server compares the name with its list.
func TestRealityKeepsItsServerName(t *testing.T) {
	tls := `"tls":{"enabled":true,"server_name":"www.example.com","utls":{"enabled":true,"fingerprint":"chrome"},"reality":{"enabled":true,"public_key":"jNXHt1yRo0vDuchQlIP6Z0ZvjT3KtzVI-T4E7RoLJS0","short_id":"0123456789abcdef"}}`
	ws := `"transport":{"type":"grpc","service_name":"s"}`
	hopts := testOptions()
	require.NoError(t, json.Unmarshal([]byte(`{"tls-tricks":{"enable-fragment":true,"mixed-sni-case":true}}`), hopts))
	built, err := BuildConfig(libbox.BaseContext(nil), hopts, &ReadOptions{Content: outbounds(
		`{"type":"vless","tag":"vless","server":"192.0.2.9","server_port":443,"uuid":"bf000d23-0752-40b4-affe-68f7707a9661",`+tls+`,`+ws+`}`,
		`{"type":"trojan","tag":"trojan","server":"192.0.2.9","server_port":443,"password":"p",`+tls+`,`+ws+`}`,
		`{"type":"vmess","tag":"vmess","server":"192.0.2.9","server_port":443,"uuid":"bf000d23-0752-40b4-affe-68f7707a9661",`+tls+`,`+ws+`}`,
	)})
	require.NoError(t, err)
	seen := 0
	for _, outbound := range built.Outbounds {
		if wrapper, hasTLS := outbound.Options.(option.OutboundTLSOptionsWrapper); hasTLS {
			seen++
			tricks := wrapper.TakeOutboundTLSOptions().TLSTricks
			require.True(t, tricks == nil || !tricks.MixedCaseSNI, outbound.Tag)
			require.False(t, outbound.Options.(option.DialerOptionsWrapper).TakeDialerOptions().TLSFragment.Enabled, outbound.Tag)
		}
	}
	require.Equal(t, 3, seen)
}
