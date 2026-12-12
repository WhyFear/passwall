package util

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"passwall/config"
)

// WebhookClient webhook客户端
type WebhookClient struct {
	PrivateTargets []config.WebhookPrivateTarget
	Client         *http.Client
	resolver       outboundResolver
}

// NewWebhookClient 创建webhook客户端
func NewWebhookClient(targets ...config.WebhookPrivateTarget) *WebhookClient {
	client, _ := newRestrictedHTTPClient(30*time.Second, "", net.DefaultResolver)
	return &WebhookClient{
		Client: client, PrivateTargets: targets,
		resolver: net.DefaultResolver,
	}
}

type WebhookResult struct {
	Target int    `json:"target,omitempty"`
	Stage  string `json:"stage"`
	Status int    `json:"http_status,omitempty"`
}

func (r WebhookResult) Success() bool { return r.Stage == "success" }

func (wc *WebhookClient) ExecuteWebhook(webhook config.WebhookConfig, data map[string]interface{}) error {
	result := wc.Send(context.Background(), webhook, data)
	if !result.Success() {
		return fmt.Errorf("webhook %s (HTTP %d)", result.Stage, result.Status)
	}
	return nil
}

func (wc *WebhookClient) Send(parent context.Context, webhook config.WebhookConfig, data map[string]interface{}) WebhookResult {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	method := webhookMethod(webhook.Method)
	bodyContent := webhook.Body
	if method == "GET" {
		bodyContent = ""
	}
	for key, value := range data {
		bodyContent = strings.ReplaceAll(bodyContent, "{{"+key+"}}", fmt.Sprint(value))
	}
	req, err := http.NewRequestWithContext(ctx, method, webhook.URL, strings.NewReader(bodyContent))
	if err != nil {
		return WebhookResult{Stage: "invalid_url"}
	}
	if method == "GET" && len(data) > 0 {
		q := req.URL.Query()
		for k, v := range data {
			q.Add(k, fmt.Sprint(v))
		}
		req.URL.RawQuery = q.Encode()
	}
	// 处理请求头
	if webhook.Header != "" {
		headers := strings.Split(webhook.Header, "\n")
		for _, header := range headers {
			if header == "" {
				continue
			}
			parts := strings.SplitN(header, ":", 2)
			if len(parts) == 2 {
				key := strings.TrimSpace(parts[0])
				value := strings.TrimSpace(parts[1])
				if key != "" && value != "" {
					req.Header.Set(key, value)
				}
			}
		}
	}

	// 设置默认Content-Type
	if method != "GET" && bodyContent != "" && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}

	client, stage := wc.clientFor(ctx, method, req.URL)
	if stage != "" {
		return WebhookResult{Stage: stage}
	}
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return WebhookResult{Stage: "timeout"}
		}
		if errors.Is(err, context.Canceled) {
			return WebhookResult{Stage: "canceled"}
		}
		return WebhookResult{Stage: "send_failed"}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return WebhookResult{Stage: "http_error", Status: resp.StatusCode}
	}
	return WebhookResult{Stage: "success", Status: resp.StatusCode}
}

func webhookMethod(method string) string {
	if method == "" {
		return http.MethodPost
	}
	return strings.ToUpper(method)
}

func (wc *WebhookClient) Validate(ctx context.Context, hook config.WebhookConfig) string {
	req, err := http.NewRequestWithContext(ctx, webhookMethod(hook.Method), hook.URL, nil)
	if err != nil {
		return "invalid_url"
	}
	_, stage := wc.clientFor(ctx, req.Method, req.URL)
	return stage
}

func (wc *WebhookClient) clientFor(ctx context.Context, method string, target *url.URL) (*http.Client, string) {
	if validateOutboundURLStructure(target) != nil || target.Fragment != "" {
		return nil, "invalid_url"
	}
	resolver := wc.resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	for _, rule := range wc.PrivateTargets {
		if rule.URL != target.String() || !strings.EqualFold(rule.Method, method) {
			continue
		}
		// Never fall back to public routing when a pinned hostname changes.
		host := target.Hostname()
		var ips []net.IPAddr
		if literal, err := netip.ParseAddr(host); err == nil {
			if literal.Zone() != "" {
				return nil, "blocked"
			}
			ips = []net.IPAddr{{IP: literal.AsSlice()}}
		} else {
			var err error
			ips, err = resolver.LookupIPAddr(ctx, host)
			if err != nil || len(ips) == 0 {
				return nil, "dns_failed"
			}
		}
		for _, resolved := range ips {
			ip, ok := netip.AddrFromSlice(resolved.IP)
			if !ok || resolved.Zone != "" || !ip.Unmap().IsPrivate() || !slices.Contains(rule.IPs, ip.Unmap()) {
				return nil, "blocked"
			}
		}
		return privateWebhookClient(ips, (&net.Dialer{}).DialContext), ""
	}
	if err := validateOutboundURL(ctx, target, resolver); err != nil {
		if errors.Is(err, errOutboundDNS) {
			return nil, "dns_failed"
		}
		return nil, "blocked"
	}
	if wc.Client == nil {
		return nil, "unavailable"
	}
	client := *wc.Client
	check := restrictedRedirectPolicy(resolver)
	previous := client.CheckRedirect
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if err := check(req, via); err != nil {
			return err
		}
		if previous != nil {
			return previous(req, via)
		}
		return nil
	}
	return &client, ""
}

func privateWebhookClient(ips []net.IPAddr, dial func(context.Context, string, string) (net.Conn, error)) *http.Client {
	// A dedicated transport prevents DNS changes, ambient proxies and connection reuse across rules.
	tr := &http.Transport{DisableKeepAlives: true}
	tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		_, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		for _, ip := range ips {
			var conn net.Conn
			conn, err = dial(ctx, network, net.JoinHostPort(ip.IP.String(), port))
			if err == nil {
				return conn, nil
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
		}
		return nil, err
	}
	return &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// ExecuteWebhooks 批量执行webhooks
func (wc *WebhookClient) ExecuteWebhooks(webhooks []config.WebhookConfig, data map[string]interface{}) []error {
	var errors []error

	for index, webhook := range webhooks {
		if err := wc.ExecuteWebhook(webhook, data); err != nil {
			errors = append(errors, fmt.Errorf("webhook #%d failed: %w", index+1, err))
		}
	}

	return errors
}
