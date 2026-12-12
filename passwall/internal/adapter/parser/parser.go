package parser

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	log "github.com/sirupsen/logrus"

	"passwall/internal/model"
	"passwall/internal/util"
)

const defaultHysteriaSpeed = 100 * 1024 * 1024

// Parser 解析器接口
type Parser interface {
	// Parse 解析配置内容，返回代理列表
	Parse(content []byte) ([]*model.Proxy, error)
	// CanParse 判断是否可以解析指定内容
	CanParse(content []byte) bool
	// GetType 获取解析器名称
	GetType() model.SubscriptionType
}

// ParserFactory 解析器工厂
type ParserFactory interface {
	// RegisterParser 注册解析器
	RegisterParser(typeName string, parser Parser)
	// GetParser 获取解析器
	GetParser(typeName string, content []byte) (Parser, error)
}

// DefaultParserFactory 默认解析器工厂实现
type DefaultParserFactory struct {
	parsers map[string]Parser
}

// NewParserFactory 创建解析器工厂
func NewParserFactory() ParserFactory {
	return &DefaultParserFactory{
		parsers: make(map[string]Parser),
	}
}

// RegisterParser 注册解析器
func (f *DefaultParserFactory) RegisterParser(typeName string, parser Parser) {
	f.parsers[typeName] = parser
}

// GetParser 获取解析器
func (f *DefaultParserFactory) GetParser(typeName string, content []byte) (Parser, error) {
	switch typeName {
	case "auto":
		return f.AutoDetectParser(content)
	default:
		parser, exists := f.parsers[typeName]
		if !exists {
			return nil, fmt.Errorf("parser not found for type: %s", typeName)
		}
		return parser, nil
	}
}

// AutoDetectParser 自动检测内容类型并返回合适的解析器
func (f *DefaultParserFactory) AutoDetectParser(content []byte) (Parser, error) {
	for _, parser := range f.parsers {
		if parser.CanParse(content) {
			return parser, nil
		}
	}
	return nil, errors.New("no suitable parser found for the content")
}

type rejectedEntry struct {
	index  int
	field  string
	reason string
}

type rejectedEntries []rejectedEntry

func (r rejectedEntries) Error() string { return fmt.Sprintf("rejected %d nodes", len(r)) }

type proxyList struct {
	nodes    []*model.Proxy
	rejected rejectedEntries
}

func (l *proxyList) add(index int, cfg map[string]any) {
	// JSON encoding would silently replace invalid UTF-8 in credentials.
	if field := invalidField(cfg); field != "" {
		l.rejected = append(l.rejected, rejectedEntry{index, field, "invalid_text"})
		return
	}
	node, err := parseProxies(cfg)
	if err != nil {
		l.rejected = append(l.rejected, rejectedEntry{index, "node", "invalid_config"})
		return
	}
	l.nodes = append(l.nodes, node)
}

func (l *proxyList) result() ([]*model.Proxy, error) {
	if len(l.rejected) > 0 {
		return l.nodes, l.rejected
	}
	return l.nodes, nil
}

func invalidField(cfg map[string]any) string {
	for _, field := range []string{"name", "type", "server", "username", "password", "token", "uuid", "auth_str", "auth-str", "auth", "psk", "private-key", "public-key", "pre-shared-key"} {
		if value, ok := cfg[field].(string); ok && !model.ValidText(value) {
			return field
		}
	}
	return ""
}

// ParseForStorage shares the final check before deduplication, lookup and insert.
func ParseForStorage(p Parser, content []byte, subscriptionID uint) ([]*model.Proxy, int, error) {
	nodes, err := p.Parse(content)
	var rejected rejectedEntries
	if err != nil && !errors.As(err, &rejected) {
		return nil, 0, err
	}
	valid := nodes[:0]
	for index, node := range nodes {
		if node == nil || !model.ValidText(node.Name, string(node.Type), node.Domain, node.Password, node.Config) {
			rejected = append(rejected, rejectedEntry{index + 1, "node", "invalid_text"})
			continue
		}
		valid = append(valid, node)
	}
	for _, entry := range rejected {
		log.Warnf("订阅[ID:%d] 跳过节点 #%d field=%s reason=%s", subscriptionID, entry.index, entry.field, entry.reason)
	}
	return valid, len(rejected), nil
}

func parseProxies(proxy map[string]any) (*model.Proxy, error) {
	singleProxy := model.Proxy{}
	name, err := requiredString(proxy, "name")
	if err != nil {
		return nil, err
	}
	proxyType, err := requiredString(proxy, "type")
	if err != nil {
		return nil, err
	}
	server, err := requiredString(proxy, "server")
	if err != nil {
		return nil, err
	}
	singleProxy.Name = name
	singleProxy.Type = model.StringToProxyType(proxyType)
	singleProxy.Domain = server
	// 根据不同类型处理端口值
	switch portValue := proxy["port"].(type) {
	case int:
		singleProxy.Port = portValue
	case float64:
		singleProxy.Port = int(portValue)
	case string:
		port, err := strconv.Atoi(portValue)
		if err != nil {
			return nil, fmt.Errorf("解析端口错误: %T", err)
		}
		singleProxy.Port = port
	case nil:
		return nil, fmt.Errorf("端口值不能为空")
	default:
		return nil, fmt.Errorf("不支持的端口类型: %T", proxy["port"])
	}

	if err := util.ValidateByType(singleProxy.Type, proxy); err != nil {
		log.Errorf("校验代理配置失败，error type: %T", err)
		return nil, fmt.Errorf("校验代理配置失败: %T", err)
	}

	// fixme 特化处理一下:[ proxy 'h2-opts.path' expected type 'string', got unconvertible type '[]interface {}'" ]
	if proxy["h2-opts"] != nil {
		h2opts, ok := proxy["h2-opts"].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("h2-opts 类型错误: %T", proxy["h2-opts"])
		}
		// 处理path字段，支持[]string和string两种类型
		if h2opts["path"] != nil {
			switch pathValue := h2opts["path"].(type) {
			case string:
				// 已经是字符串类型，无需处理
			case []string:
				if len(pathValue) > 0 && pathValue[0] != "" {
					h2opts["path"] = pathValue[0]
				}
			default:
				log.Errorf("不支持的h2-opts.path类型: %T", h2opts["path"])
			}
		}
	}
	// fixme 特化处理hysteria的up和down在mihomo里不能为0，且不能为科学计数法的问题
	if singleProxy.Type == model.ProxyTypeHysteria || singleProxy.Type == model.ProxyTypeHysteria2 {
		defaultZero := singleProxy.Type == model.ProxyTypeHysteria
		normalizeHysteriaSpeedField(proxy, "up", defaultZero)
		normalizeHysteriaSpeedField(proxy, "down", defaultZero)
	}

	// 提取密码字段用于唯一键区分
	singleProxy.Password = util.GetPasswordFromConfig(singleProxy.Type, proxy)

	// 整个proxy是一个map，需要转换成json格式
	jsonData, err := json.Marshal(proxy)
	if err != nil {
		err = fmt.Errorf("marshal proxy error: %T", err)
		return nil, err
	}

	singleProxy.Config = string(jsonData)
	return &singleProxy, nil
}

func requiredString(values map[string]any, key string) (string, error) {
	value, ok := values[key].(string)
	if !ok || strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("%s 必须是非空字符串", key)
	}
	return value, nil
}

func normalizeHysteriaSpeedField(proxy map[string]any, field string, defaultZero bool) {
	value, exists := proxy[field]
	if !exists || value == nil {
		return
	}

	normalized, ok := normalizeHysteriaSpeedValue(value, defaultZero)
	if !ok {
		log.Errorf("不支持的hysteria.%s类型: %T", field, value)
		return
	}
	proxy[field] = normalized
}

func normalizeHysteriaSpeedValue(value any, defaultZero bool) (any, bool) {
	switch v := value.(type) {
	case int:
		return normalizeHysteriaIntegerSpeed(int64(v), defaultZero), true
	case int64:
		return normalizeHysteriaIntegerSpeed(v, defaultZero), true
	case float64:
		return normalizeHysteriaFloatSpeed(v, defaultZero), true
	case float32:
		return normalizeHysteriaFloatSpeed(float64(v), defaultZero), true
	case string:
		return normalizeHysteriaStringSpeed(v, defaultZero), true
	default:
		return nil, false
	}
}

func normalizeHysteriaIntegerSpeed(value int64, defaultZero bool) any {
	if value == 0 && defaultZero {
		return defaultHysteriaSpeed
	}
	return value
}

func normalizeHysteriaFloatSpeed(value float64, defaultZero bool) any {
	if value == 0 && defaultZero {
		return defaultHysteriaSpeed
	}
	if normalized, ok := decimalIntegerSpeed(value); ok {
		return normalized
	}
	return value
}

func normalizeHysteriaStringSpeed(value string, defaultZero bool) any {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		if defaultZero {
			return strconv.Itoa(defaultHysteriaSpeed)
		}
		return value
	}

	if parsed, err := strconv.ParseFloat(trimmed, 64); err == nil {
		if parsed == 0 && defaultZero {
			return strconv.Itoa(defaultHysteriaSpeed)
		}
		if normalized, ok := decimalIntegerSpeed(parsed); ok {
			return normalized
		}
	}

	return trimmed
}

func decimalIntegerSpeed(value float64) (string, bool) {
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 || value != math.Trunc(value) {
		return "", false
	}
	return strconv.FormatFloat(value, 'f', 0, 64), true
}
