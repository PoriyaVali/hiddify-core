package config

import (
	"context"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	mDNS "github.com/miekg/dns"
	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/experimental/libbox"
	"github.com/sagernet/sing/service"
	"github.com/stretchr/testify/require"
)

// zone is a DNS server on this machine, for direct and for proxied names.
type zone struct {
	address atomic.Pointer[netip.Addr] // nil: there is no such name
	queries atomic.Int32
}

const zoneTTL = 1 // second

func (z *zone) ServeDNS(w mDNS.ResponseWriter, query *mDNS.Msg) {
	z.queries.Add(1)
	response := new(mDNS.Msg)
	response.SetReply(query)
	name := query.Question[0].Name
	if address := z.address.Load(); address == nil {
		response.Rcode = mDNS.RcodeNameError
		response.Ns = []mDNS.RR{&mDNS.SOA{Hdr: mDNS.RR_Header{Name: name, Rrtype: mDNS.TypeSOA, Class: mDNS.ClassINET, Ttl: zoneTTL}, Ns: name, Mbox: name, Minttl: zoneTTL}}
	} else if query.Question[0].Qtype == mDNS.TypeA {
		response.Answer = []mDNS.RR{&mDNS.A{Hdr: mDNS.RR_Header{Name: name, Rrtype: mDNS.TypeA, Class: mDNS.ClassINET, Ttl: zoneTTL}, A: net.IP(address.AsSlice())}}
	}
	w.WriteMsg(response)
}

func (z *zone) move(address string) {
	parsed := netip.MustParseAddr(address)
	z.address.Store(&parsed)
}

// startWithZone starts a core whose only node goes straight out, so that names
// behind the proxy are resolved here as well.
func startWithZone(t *testing.T) (*zone, adapter.DNSRouter, adapter.DNSTransportManager) {
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	require.NoError(t, err)
	z := new(zone)
	server := &mDNS.Server{PacketConn: conn, Handler: z}
	go server.ActivateAndServe()
	t.Cleanup(func() { server.Shutdown() })

	hopts := testOptions()
	hopts.RemoteDnsAddress = "udp://" + conn.LocalAddr().String()
	hopts.DirectDnsAddress = hopts.RemoteDnsAddress
	ctx := libbox.BaseContext(nil)
	built, err := BuildConfig(ctx, hopts, &ReadOptions{Content: outbounds(`{"type":"direct","tag":"out"}`)})
	require.NoError(t, err)
	core, err := box.New(box.Options{Context: ctx, Options: *built})
	require.NoError(t, err)
	t.Cleanup(func() { core.Close() })
	require.NoError(t, core.Start())
	return z, service.FromContext[adapter.DNSRouter](ctx), service.FromContext[adapter.DNSTransportManager](ctx)
}

// A panel moves a node to another address once the old one is blocked. Answers
// used to stay for as long as the core ran.
func TestANodeThatMovesIsFound(t *testing.T) {
	z, router, transports := startWithZone(t)
	direct, found := transports.Transport(DNSDirectTag)
	require.True(t, found)
	lookup := func() string {
		addresses, _ := router.Lookup(context.Background(), "node.example.com", adapter.DNSQueryOptions{Transport: direct})
		if len(addresses) == 0 {
			return ""
		}
		return addresses[0].String()
	}
	require.Equal(t, "", lookup())
	z.move("192.0.2.1")
	require.Eventually(t, func() bool { return lookup() == "192.0.2.1" }, 5*time.Second, 100*time.Millisecond, "it is there now")
	z.move("192.0.2.2")
	require.Eventually(t, func() bool { return lookup() == "192.0.2.2" }, 5*time.Second, 100*time.Millisecond, "it has moved")
}

// What the applications of the user are told, and may keep themselves.
func TestASiteThatMovesIsFound(t *testing.T) {
	z, router, _ := startWithZone(t)
	ask := func() (address string, lifetime uint32) {
		query := new(mDNS.Msg)
		query.SetQuestion("site.example.com.", mDNS.TypeA)
		response, err := router.Exchange(adapter.WithContext(context.Background(), new(adapter.InboundContext)), query, adapter.DNSQueryOptions{})
		require.NoError(t, err)
		for _, record := range append(response.Answer, response.Ns...) {
			lifetime = max(lifetime, record.Header().Ttl)
			if a, isAddress := record.(*mDNS.A); isAddress {
				address = a.A.String()
			}
		}
		return
	}
	is := func(want string) func() bool {
		return func() bool {
			address, lifetime := ask()
			require.LessOrEqual(t, lifetime, uint32(zoneTTL))
			return address == want
		}
	}
	require.True(t, is("")())
	z.move("192.0.2.1")
	require.Eventually(t, is("192.0.2.1"), 5*time.Second, 100*time.Millisecond)
	z.move("192.0.2.2")
	require.Eventually(t, is("192.0.2.2"), 5*time.Second, 100*time.Millisecond)
	require.Less(t, z.queries.Load(), int32(20), "and most of the answers still come from the cache")
}
