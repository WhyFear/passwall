package parser

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClashParser_Parse(t *testing.T) {
	contentList := []string{
		"{name: name, server: 127.0.0.1, port: 444, type: trojan, password: password, sni: www.baidu.com, skip-cert-verify: true}",
		"alpn:\n      - h3\n    auth_str: baidu.com\n    down: ''\n    name: test\n    obfs: ''\n    port: 46938\n    protocol: ''\n    server: 127.0.0.1\n    skip-cert-verify: true\n    sni: apple.com\n    type: hysteria\n    up: ''\n    auth-str: baidu.com\n    delay: 2031",
	}
	proxiesYaml := make([]string, 0, len(contentList))
	proxiesYaml = append(proxiesYaml, "proxies:")
	for _, proxy := range contentList {
		proxiesYaml = append(proxiesYaml, fmt.Sprintf(`  - %s`, proxy))
	}
	content := []byte(strings.Join(proxiesYaml, "\n"))

	p := NewClashParser()

	proxies, _ := p.Parse(content)

	assert.Equal(t, len(contentList), len(proxies))
}

func TestClashParser_NormalizesHysteriaScientificSpeed(t *testing.T) {
	content := []byte(`proxies:
  - name: test
    server: 127.0.0.1
    port: 46938
    type: hysteria
    auth-str: baidu.com
    up: "5E+02"
    down: "5e+02"
`)

	p := NewClashParser()
	proxies, err := p.Parse(content)

	require.NoError(t, err)
	require.Len(t, proxies, 1)

	config := make(map[string]any)
	require.NoError(t, json.Unmarshal([]byte(proxies[0].Config), &config))
	assert.Equal(t, "500", config["up"])
	assert.Equal(t, "500", config["down"])
}

func TestClashParser_DefaultsEmptyHysteriaSpeed(t *testing.T) {
	content := []byte(`proxies:
  - name: test
    server: 127.0.0.1
    port: 46938
    type: hysteria
    auth-str: baidu.com
    up: ""
    down: ""
`)

	p := NewClashParser()
	proxies, err := p.Parse(content)

	require.NoError(t, err)
	require.Len(t, proxies, 1)

	config := make(map[string]any)
	require.NoError(t, json.Unmarshal([]byte(proxies[0].Config), &config))
	assert.Equal(t, strconv.Itoa(defaultHysteriaSpeed), config["up"])
	assert.Equal(t, strconv.Itoa(defaultHysteriaSpeed), config["down"])
}

func TestClashParser_CanNotParse(t *testing.T) {
	contentList := []string{
		"{name: name, server: 127.0.0.1, port: 443, type: ss, cipher: ss, password: password}",
		"{name: name, server: 127.0.0.1, port: 443, type: ss, cipher: aes-256-cfb}",
	}
	proxiesYaml := make([]string, 0, len(contentList))
	proxiesYaml = append(proxiesYaml, "proxies:")
	for _, proxy := range contentList {
		proxiesYaml = append(proxiesYaml, fmt.Sprintf(`  - %s`, proxy))
	}
	content := []byte(strings.Join(proxiesYaml, "\n"))

	p := NewClashParser()

	proxies, _ := p.Parse(content)

	assert.Equal(t, 0, len(proxies))
}

func TestClashParser_CanParse(t *testing.T) {
	content := "proxies:\n  - {name: name, server: 127.0.0.1, port: 443, type: ss, cipher: aes-256-cfb}"
	p := NewClashParser()
	assert.True(t, p.CanParse([]byte(content)))
}

func TestClashParser_CantParse(t *testing.T) {
	content1 := ""
	content2 := "vless://a2eda8e1-4452-481b-9a71-aab18d3ed17e@188.245.181.233:8880?"
	content3 := "proxies-group:\n  - {name: name, server: 127.0.0.1, port: 443, type: ss, cipher: aes-256-cfb}"
	p := NewClashParser()
	assert.False(t, p.CanParse([]byte(content1)))
	assert.False(t, p.CanParse([]byte(content2)))
	assert.False(t, p.CanParse([]byte(content3)))
}

func TestClashParserSkipsMalformedNodesWithoutPanicking(t *testing.T) {
	content := []byte(`proxies:
  - {name: valid, server: 127.0.0.1, port: 443, type: trojan, password: secret}
  - {server: 127.0.0.2, port: 443, type: trojan, password: secret}
  - {name: wrong-server, server: 123, port: 443, type: trojan, password: secret}
  - {name: wrong-h2, server: 127.0.0.3, port: 443, type: trojan, password: secret, h2-opts: invalid}
`)

	proxies, rejected, err := ParseForStorage(NewClashParser(), content, 42)

	require.NoError(t, err)
	require.Equal(t, 3, rejected)
	require.Len(t, proxies, 1)
	assert.Equal(t, "valid", proxies[0].Name)
}

func TestClashParserIsolatesMalformedItemsWithAutoDetection(t *testing.T) {
	factory := NewParserFactory()
	factory.RegisterParser("clash", NewClashParser())
	factory.RegisterParser("share_url", NewShareURLParser())
	const good = "  - {name: valid, type: trojan, server: ok.test, port: 443, password: 'real�value'}\n"
	for _, bad := range []string{
		"  - malformed\n",
		"  - null\n",
		"  - {name: a, type: trojan, server: bad.test, port: 443, password: !!binary /w==}\n",
		"  - {name: a, type: tuic, server: bad.test, port: 443, token: \"ab\x00cd\"}\n",
		"  - name: a\n    type: trojan\n    server: bad.test\n    port: 443\n    password: \"ab\xffcd\"\n",
		"  - {name: a, type: trojan, server: bad.test, port: 443, nested: [a, {key: \"ab\xffcd\"}]}\n",
	} {
		content := []byte("proxies:\n" + bad + good)
		require.False(t, NewShareURLParser().CanParse(content))
		for _, mode := range []string{"auto", "clash"} {
			p, err := factory.GetParser(mode, content)
			require.NoError(t, err)
			require.IsType(t, &ClashParser{}, p)
			nodes, rejected, err := ParseForStorage(p, content, 103)
			require.NoError(t, err)
			require.Len(t, nodes, 1)
			require.Equal(t, 1, rejected)
			require.Equal(t, "real�value", nodes[0].Password)
		}
	}
}

func TestClashParserAcceptsUTF16YAML(t *testing.T) {
	content := []byte{0xff, 0xfe}
	for _, b := range []byte("proxies: [{name: ok, type: trojan, server: ok.test, port: 443, password: abc}]") {
		content = append(content, b, 0)
	}
	p := NewClashParser()
	require.True(t, p.CanParse(content))
	nodes, err := p.Parse(content)
	require.NoError(t, err)
	require.Len(t, nodes, 1)
	require.Equal(t, "abc", nodes[0].Password)
}
