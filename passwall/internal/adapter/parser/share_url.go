package parser

import (
	"bytes"
	"strings"

	"passwall/internal/model"

	"github.com/metacubex/mihomo/common/convert"
)

// ShareURLParser 分享链接解析器
type ShareURLParser struct{}

// NewShareURLParser 创建分享链接解析器
func NewShareURLParser() Parser {
	return &ShareURLParser{}
}

// Parse 解析分享链接
func (p *ShareURLParser) Parse(content []byte) ([]*model.Proxy, error) {
	lines := bytes.Split(convert.DecodeBase64(content), []byte("\n"))
	var list proxyList
	var indexes []int
	multi := false
	for i, raw := range lines {
		raw = bytes.TrimSpace(raw)
		line := string(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") {
			lines[i] = nil
			continue
		}
		scheme, body, found := strings.Cut(line, "://")
		if !model.ValidText(line) || (strings.EqualFold(scheme, "vmess") && !model.ValidText(string(convert.DecodeBase64([]byte(body))))) {
			list.rejected = append(list.rejected, rejectedEntry{i + 1, "source", "invalid_text"})
			lines[i] = nil
			continue
		}
		if !found {
			list.rejected = append(list.rejected, rejectedEntry{i + 1, "source", "invalid_url"})
			lines[i] = nil
			continue
		}
		lines[i] = raw
		indexes = append(indexes, i)
		multi = multi || strings.EqualFold(scheme, "mierus")
	}

	// 整包转换保留 Mihomo 的同名编号。丢行或一行多端口时再定位原始行号。
	proxies, err := convert.ConvertsV2Ray(bytes.Join(lines, []byte("\n")))
	if err != nil {
		if len(indexes) == 0 && len(list.rejected) == 0 {
			return nil, err
		}
		for _, i := range indexes {
			list.rejected = append(list.rejected, rejectedEntry{i + 1, "source", "invalid_url"})
		}
		return list.result()
	}
	offset := 0
	for _, i := range indexes {
		count := 1
		if multi || len(proxies) != len(indexes) {
			nodes, err := convert.ConvertsV2Ray(lines[i])
			if err != nil || len(nodes) == 0 {
				list.rejected = append(list.rejected, rejectedEntry{i + 1, "source", "invalid_url"})
				continue
			}
			count = len(nodes)
		}
		for range count {
			list.add(i+1, proxies[offset])
			offset++
		}
	}
	return list.result()
}

// CanParse 判断是否可以解析分享链接
func (p *ShareURLParser) CanParse(content []byte) bool {
	_, _, err := decodeClash(content)
	return err != nil
}

// GetName 获取解析器名称
func (p *ShareURLParser) GetType() model.SubscriptionType {
	return model.SubscriptionTypeShareURL
}
