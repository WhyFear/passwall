package speedtester

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"testing"
	"time"

	"passwall/internal/model"

	"github.com/metacubex/mihomo/constant/features"
	"github.com/metacubex/mipstack"
	wireguard "github.com/metacubex/sing-wireguard"
	"github.com/metacubex/sing/common/metadata"
	"github.com/metacubex/wireguard-go/device"
	"github.com/metacubex/wireguard-go/tun"
	"github.com/stretchr/testify/require"
)

// Keep both ends in userspace and bind the peer only to loopback.
type testTunnel struct {
	*mipstack.Stack
	events chan tun.Event
}

func (t *testTunnel) File() *os.File           { return nil }
func (t *testTunnel) Events() <-chan tun.Event { return t.events }
func (t *testTunnel) Close() error             { close(t.events); return t.Stack.Close() }

type loopbackBind struct{ net.PacketConn }

func (b loopbackBind) ListenPacket(context.Context, metadata.Socksaddr) (net.PacketConn, error) {
	return b.PacketConn, nil
}
func (b loopbackBind) DialContext(context.Context, string, metadata.Socksaddr) (net.Conn, error) {
	return nil, net.ErrClosed
}
func (b loopbackBind) NewError(context.Context, error) {}

func TestWireGuardSpeedTest(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	client, err := ecdh.X25519().GenerateKey(rand.Reader)
	require.NoError(t, err)
	peer, err := ecdh.X25519().GenerateKey(rand.Reader)
	require.NoError(t, err)
	sock, err := net.ListenPacket("udp4", "127.0.0.1:0")
	require.NoError(t, err)
	defer sock.Close()
	stack, err := mipstack.New(mipstack.Config{LocalAddresses: []netip.Prefix{netip.MustParsePrefix("10.0.0.1/32")}, MTU: 1408})
	require.NoError(t, err)
	require.NoError(t, stack.Start())
	b := loopbackBind{sock}
	bind := wireguard.NewClientBind(ctx, b, b, false, netip.AddrPort{}, [3]uint8{})
	wg := device.NewDevice(&testTunnel{stack, make(chan tun.Event)}, bind, device.NewLogger(device.LogLevelSilent, ""), 1)
	defer wg.Close()
	require.NoError(t, wg.IpcSet(fmt.Sprintf("private_key=%x\npublic_key=%x\nallowed_ip=10.0.0.2/32\n", peer.Bytes(), client.PublicKey().Bytes())))
	require.NoError(t, wg.Up())
	listener, err := stack.ListenTCP(ctx, "tcp4", netip.MustParseAddrPort("10.0.0.1:8080"))
	require.NoError(t, err)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.URL.Query().Get("bytes") != "0" {
			_, _ = io.WriteString(w, "test payload")
		}
	})}
	go server.Serve(listener)
	defer server.Close()

	cfg := map[string]any{"name": "test", "type": "wireguard", "server": "127.0.0.1", "port": sock.LocalAddr().(*net.UDPAddr).Port,
		"ip": "10.0.0.2", "workers": 1, "private-key": base64.StdEncoding.EncodeToString(client.Bytes()), "public-key": base64.StdEncoding.EncodeToString(peer.PublicKey().Bytes())}
	tester := &ClashCoreSpeedTester{serverURL: "http://10.0.0.1:8080"}
	for _, mode := range []string{"auto", "gvisor"} {
		t.Run(mode, func(t *testing.T) {
			if mode != "auto" {
				cfg["ip-stack"] = map[string]string{"mode": mode}
			}
			raw, err := json.Marshal(cfg)
			require.NoError(t, err)
			result, err := tester.Test(ctx, &model.Proxy{Type: model.ProxyTypeWireGuard, Config: string(raw)})
			if mode == "gvisor" && !features.WithGVisor {
				require.ErrorIs(t, err, ErrUnsupported)
				return
			}
			require.NoError(t, err)
			require.Positive(t, result.DownloadSpeed)
			require.Positive(t, result.UploadSpeed)
		})
	}
}
