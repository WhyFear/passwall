package util

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"passwall/config"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWebhookClient_ExecuteWebhooks(t *testing.T) {
	var gotMethod string
	var gotHeader string
	var gotBody map[string]string

	webhookClient := &WebhookClient{
		Client: &http.Client{
			Transport: webhookRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				gotMethod = r.Method
				gotHeader = r.Header.Get("X-Test")
				defer r.Body.Close()
				_ = json.NewDecoder(r.Body).Decode(&gotBody)

				return &http.Response{
					StatusCode: http.StatusAccepted,
					Status:     "202 Accepted",
					Body:       io.NopCloser(strings.NewReader("accepted")),
					Header:     make(http.Header),
					Request:    r,
				}, nil
			}),
		},
	}
	webhooks := []config.WebhookConfig{
		{
			Name:   "webhook1",
			Method: "PUT",
			URL:    "https://93.184.216.34/webhook",
			Header: "X-Test: yes",
			Body:   `{"status":"{{status}}"}`,
		},
	}
	errs := webhookClient.ExecuteWebhooks(webhooks, map[string]interface{}{"status": "ok"})
	assert.Len(t, errs, 0)
	assert.Equal(t, http.MethodPut, gotMethod)
	assert.Equal(t, "yes", gotHeader)
	assert.Equal(t, "ok", gotBody["status"])
}

func TestWebhookClient_ExecuteWebhooksCollectsErrors(t *testing.T) {
	webhookClient := NewWebhookClient()
	errs := webhookClient.ExecuteWebhooks([]config.WebhookConfig{
		{Name: "bad", URL: ""},
	}, nil)

	assert.Len(t, errs, 1)
}

func TestWebhookClientErrorsDoNotExposeURLCredentials(t *testing.T) {
	const secret = "webhook-secret"
	webhookClient := NewWebhookClient()

	err := webhookClient.ExecuteWebhook(config.WebhookConfig{
		Method: http.MethodGet,
		URL:    "https://user:password@%41?token=" + secret,
	}, nil)

	assert.Error(t, err)
	assert.NotContains(t, err.Error(), secret)
	assert.NotContains(t, err.Error(), "password")
}

type webhookRoundTripFunc func(*http.Request) (*http.Response, error)

func (f webhookRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestPrivateWebhookRequiresExactTargetAndPinnedAddresses(t *testing.T) {
	ctx := context.Background()
	const destination = "https://notify.internal.test:9443/refresh?key=secret"
	allowed := netip.MustParseAddr("10.0.0.9")
	rule := config.WebhookPrivateTarget{Method: "PUT", URL: destination, IPs: []netip.Addr{allowed}}
	wc := NewWebhookClient(rule)
	addresses := staticResolver{"notify.internal.test": {{IP: net.ParseIP(allowed.String())}}}
	wc.resolver = addresses
	hook := config.WebhookConfig{Method: "PUT", URL: destination}
	require.Empty(t, wc.Validate(ctx, hook))
	target, err := url.Parse(destination)
	require.NoError(t, err)
	require.Error(t, validateOutboundURL(ctx, target, addresses))
	for _, changed := range []config.WebhookConfig{
		{Method: "POST", URL: destination},
		{Method: "PUT", URL: destination + "2"},
		{Method: "PUT", URL: strings.Replace(destination, "refresh", "other", 1)},
		{Method: "PUT", URL: strings.Replace(destination, "9443", "443", 1)},
		{Method: "PUT", URL: strings.Replace(destination, "https", "http", 1)},
	} {
		require.Equal(t, "blocked", wc.Validate(ctx, changed))
	}
	for _, other := range []string{"10.0.0.10", "127.0.0.1", "93.184.216.34"} {
		addresses[target.Hostname()] = []net.IPAddr{{IP: net.ParseIP(allowed.String())}, {IP: net.ParseIP(other)}}
		require.Equal(t, "blocked", wc.Validate(ctx, hook))
	}
	addresses[target.Hostname()] = []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}
	require.Equal(t, "blocked", wc.Validate(ctx, hook))
	delete(addresses, target.Hostname())
	require.Equal(t, "dns_failed", wc.Validate(ctx, hook))
	rule.URL = "http://127.0.0.1/test"
	rule.IPs = []netip.Addr{netip.MustParseAddr("127.0.0.1")}
	require.Equal(t, "blocked", NewWebhookClient(rule).Validate(ctx, config.WebhookConfig{URL: rule.URL, Method: "PUT"}))
}

func TestPrivateWebhookDialsPinnedIPAndStopsAtRedirect(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	dials := make(chan string, 2)
	hosts := make(chan string, 2)
	client := privateWebhookClient([]net.IPAddr{{IP: net.ParseIP("10.0.0.8")}}, func(ctx context.Context, network, addr string) (net.Conn, error) {
		dials <- addr
		c, s := net.Pipe()
		go func() {
			defer s.Close()
			req, err := http.ReadRequest(bufio.NewReader(s))
			if err != nil {
				return
			}
			hosts <- req.Host
			_, _ = io.WriteString(s, "HTTP/1.1 302 Found\r\nLocation: http://10.0.0.99/blocked\r\nContent-Length: 0\r\n\r\n")
		}()
		return c, nil
	})
	client.Timeout = 2 * time.Second
	res, err := client.Get("http://notify.internal.test:8080/run")
	require.NoError(t, err)
	defer res.Body.Close()
	require.Equal(t, 302, res.StatusCode)
	require.Len(t, dials, 1)
	require.Equal(t, "10.0.0.8:8080", <-dials)
	require.Equal(t, "notify.internal.test:8080", <-hosts)
}
