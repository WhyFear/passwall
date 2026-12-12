package model

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/metacubex/mihomo/adapter"
	"github.com/metacubex/mihomo/constant"
)

type IPProxy struct {
	KnownUnlock map[string]bool
	IP          string
	IPV4        string
	IPV6        string
	ProxyClient *http.Client
	adapter     constant.Proxy
}

func NewIPProxy(proxy *Proxy) *IPProxy {
	proxyClient, clashProxy := newProxyClient(proxy, 5*time.Second)
	return &IPProxy{
		ProxyClient: proxyClient, adapter: clashProxy,
	}
}

func (p *IPProxy) Close() {
	if p.ProxyClient != nil {
		p.ProxyClient.CloseIdleConnections()
	}
	if p.adapter != nil {
		_ = p.adapter.Close()
	}
}

func newProxyClient(proxyConfig *Proxy, timeout time.Duration) (*http.Client, constant.Proxy) {
	// Config 转 map
	var configMap map[string]any
	if err := json.Unmarshal([]byte(proxyConfig.Config), &configMap); err != nil {
		return nil, nil
	}
	clashProxy, err := adapter.ParseProxy(configMap)
	if err != nil {
		return nil, nil
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				host, port, err := net.SplitHostPort(addr)
				if err != nil {
					return nil, err
				}
				var u16Port uint16
				if port, err := strconv.ParseUint(port, 10, 16); err == nil {
					u16Port = uint16(port)
				}
				return clashProxy.DialContext(ctx, &constant.Metadata{
					Host:    host,
					DstPort: u16Port,
				})
			},
		},
	}, clashProxy
}
