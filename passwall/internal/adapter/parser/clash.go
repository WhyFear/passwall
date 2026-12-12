package parser

import (
	"bytes"
	"crypto/rand"
	"strings"
	"unicode/utf8"

	"passwall/internal/model"

	"gopkg.in/yaml.v3"
)

// ClashParser Clash配置解析器
type ClashParser struct{}

// NewClashParser 创建Clash解析器
func NewClashParser() Parser {
	return &ClashParser{}
}

type RawConfig struct {
	Proxies   []yaml.Node               `yaml:"proxies"`
	Providers map[string]map[string]any `yaml:"proxy-providers"`
}

// 仅为读取 YAML 结构临时标记坏字节，包含标记的节点不能进入存储。
func decodeClash(content []byte) (RawConfig, string, error) {
	var cfg RawConfig
	err := yaml.Unmarshal(content, &cfg)
	if err == nil || (utf8.Valid(content) && bytes.IndexByte(content, 0) < 0) {
		return cfg, "", err
	}
	marker := "<" + rand.Text() + ">"
	content = bytes.ReplaceAll(content, []byte{0}, []byte{0xff})
	content = bytes.ToValidUTF8(content, []byte(marker))
	cfg = RawConfig{}
	err = yaml.Unmarshal(content, &cfg)
	return cfg, marker, err
}

func containsMarker(value any, marker string) bool {
	switch v := value.(type) {
	case string:
		return strings.Contains(v, marker)
	case map[string]any:
		for k, item := range v {
			if strings.Contains(k, marker) || containsMarker(item, marker) {
				return true
			}
		}
	case []any:
		for _, item := range v {
			if containsMarker(item, marker) {
				return true
			}
		}
	}
	return false
}

// Parse 解析Clash配置
func (p *ClashParser) Parse(content []byte) ([]*model.Proxy, error) {
	raw, marker, err := decodeClash(content)
	if err != nil {
		return nil, err
	}
	var list proxyList
	for i, entry := range raw.Proxies {
		var cfg map[string]any
		if err := entry.Decode(&cfg); err != nil {
			list.rejected = append(list.rejected, rejectedEntry{i + 1, "node", "invalid_config"})
			continue
		}
		if marker != "" && containsMarker(cfg, marker) {
			list.rejected = append(list.rejected, rejectedEntry{i + 1, "source", "invalid_text"})
			continue
		}
		list.add(i+1, cfg)
	}
	return list.result()
}

// CanParse 判断是否可以解析Clash配置
func (p *ClashParser) CanParse(content []byte) bool {
	cfg, _, err := decodeClash(content)
	return err == nil && cfg.Proxies != nil
}

func (p *ClashParser) GetType() model.SubscriptionType {
	return model.SubscriptionTypeClash
}
