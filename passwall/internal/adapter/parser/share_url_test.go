package parser

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	log "github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestShareURLParser_Parse(t *testing.T) {
	contentList := []string{
		"hysteria2://e6d8d743-a9bc-48c9-be99-8f3cc94d19e1@asg.gate.top:1008?sni=asg.pagate.top#%F0%9F%87%B8%F0%9F%87%AC%E6%96%B0%E5%8A%A0%E5%9D%A12%20%7C%20%E2%AC%87%EF%B8%8F%205.7MB/s",
		"vmess://ewogICJhZGQiOiAiMTc0OTM4Mjk0MS50ZW5jZW50YXBwLmNuIiwKICAiYWlkIjogMCwKICAiaWQiOiAiNzhkMjdkOTQtNmU1Mi00MzY0LWI0ZDUtNmNjYjA0ZDZlNjliIiwKICAicG9ydCI6IDIwNTMsCiAgInBzIjogIuW+t+Wbvee6veS8puWgoTEgfCAweCIsCiAgInRscyI6IHRydWUsCiAgInR5cGUiOiAibm9uZSIsCiAgInYiOiAiMiIKfQ==",
		"vless://904cdf83-1b0c-4cd5-a0c1-6690c1ee6319@zula.ir:2087?alpn=h2%2Chttp%2F1.1&fp=chrome&host=rita.adaspoloandco.com&path=%2Fdownloader&security=tls&sni=rita.adaspoloandco.com&type=ws#%E6%B1%9F%E6%B1%9F%E7%BE%8E%E5%9B%BD%20IEPL%EF%BD%9C%E5%85%AC%E7%9B%8A%20746",
		"trojan://bd77bfe8-e0f3-11ec-bd7c-f23c913c8d2b@e312e558-sxusg0-t3f7qr-141tv.cu.plebai.net:15229?sni=e312e558-sxusg0-t3f7qr-141tv.cu.plebai.net#%E7%BE%8E%E5%9B%BD%20-%20%E8%8A%9D%E5%8A%A0%E5%93%A5%20-%20Sharktech%20-%2026",
		"ss://YWVzLTI1Ni1jZmI6cXdlclJFV1FAQA==@125.141.31.72:15098#%F0%9F%87%B0%F0%9F%87%B72%20%7C%20%201.5MB/s%7C44%25%7COpenai",
		//"anytls://9f125839-3a31-4d55-89fd-b59d251efa53@sg1.bppp.shop:22311?insecure=1&sni=sg1.bppp.shop#%F0%9F%87%B8%F0%9F%87%AC%E6%96%B0%E5%8A%A0%E5%9D%A15%20%7C%20%E2%AC%87%EF%B8%8F%201.7MB/s",
	}
	content := []byte(strings.Join(contentList, "\n"))

	p := NewShareURLParser()

	proxies, _ := p.Parse(content)

	assert.Equal(t, len(contentList), len(proxies))
}

func TestShareURLParser_NormalizesHysteriaScientificSpeed(t *testing.T) {
	content := []byte("hysteria://127.0.0.1:46938?auth=baidu.com&upmbps=5E%2B02&downmbps=5E%2B02#test")

	p := NewShareURLParser()
	proxies, err := p.Parse(content)

	require.NoError(t, err)
	require.Len(t, proxies, 1)

	config := make(map[string]any)
	require.NoError(t, json.Unmarshal([]byte(proxies[0].Config), &config))
	assert.Equal(t, "500", config["up"])
	assert.Equal(t, "500", config["down"])
}

func TestShareURLParser_CanNotParse(t *testing.T) {
	contentList := []string{
		"notls://9f125839-3a31-4d55-89fd-b59d251efa53@sg1.bppp.shop:22311?insecure=1&sni=sg1.bppp.shop#%F0%9F%87%B8%F0%9F%87%AC%E6%96%B0%E5%8A%A0%E5%9D%A15%20%7C%20%E2%AC%87%EF%B8%8F%201.7MB/s",
	}
	content := []byte(strings.Join(contentList, "\n"))

	p := NewShareURLParser()

	proxies, _ := p.Parse(content)

	assert.Equal(t, 0, len(proxies))
}

func TestShareURLParser_HTTPTransports(t *testing.T) {
	for _, tt := range []struct {
		query, network string
		path           any
	}{
		{"type=tcp&headerType=http", "http", []any{"/"}},
		{"type=h2", "h2", "/"},
	} {
		nodes, err := NewShareURLParser().Parse([]byte("vless://00000000-0000-4000-8000-000000000001@example.test:443?" + tt.query + "#test"))
		require.NoError(t, err)
		require.Len(t, nodes, 1)
		var cfg map[string]any
		require.NoError(t, json.Unmarshal([]byte(nodes[0].Config), &cfg))
		require.Equal(t, tt.network, cfg["network"])
		opts, ok := cfg[tt.network+"-opts"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, tt.path, opts["path"])
	}
}

func TestShareURLParser_CanParseChecker(t *testing.T) {
	content1 := ""
	content2 := "proxies-group:\n  - {name: name, server: 127.0.0.1, port: 443, type: ss, cipher: aes-256-cfb}"
	content3 := "vless://a2eda8e1-4452-481b-9a71-aab18d3ed17e@188.245.181.233:8880?"
	content4 := "c29tZXN0cmluZ3NoZXJl"
	p := NewShareURLParser()
	assert.False(t, p.CanParse([]byte(content1)))
	assert.False(t, p.CanParse([]byte(content2)))
	assert.True(t, p.CanParse([]byte(content3)))
	assert.True(t, p.CanParse([]byte(content4)))
}

func TestShareURLRejectsBadTextBeforeDecodingAndLookup(t *testing.T) {
	var output bytes.Buffer
	defer log.SetOutput(log.StandardLogger().Out)
	log.SetOutput(&output)
	malformed := base64.StdEncoding.EncodeToString([]byte("{\"ps\":\"broken\",\"add\":\"example.test\",\"port\":443,\"id\":\"hidden\xffsecret\"}"))
	input := strings.Join([]string{
		"vmess://" + malformed,
		"vless://hidden%FFsecret@example.test:443#bad",
		"hysteria://example.test:443?auth=hidden%00secret#bad",
		"tuic://hidden%FFsecret@example.test:443#bad",
		"tuic://hidden%00secret@example.test:443#bad",
		"trojan://hidden\x00secret@example.test:443#bad",
		"trojan://good@example.test:443#ok",
	}, "\n")
	for _, content := range []string{input, base64.StdEncoding.EncodeToString([]byte(input))} {
		nodes, n, err := ParseForStorage(NewShareURLParser(), []byte(content), 103)
		require.NoError(t, err)
		require.Equal(t, 6, n)
		require.Len(t, nodes, 1)
		require.Equal(t, "good", nodes[0].Password)
	}
	require.Contains(t, output.String(), "订阅[ID:103] 跳过节点 #1")
	require.NotContains(t, output.String(), "secret")
	require.NotContains(t, output.String(), malformed)
}

func TestShareURLCountsDroppedLinesAndPreservesDuplicateNames(t *testing.T) {
	body := strings.Join([]string{
		"# comment", "", "trojan://ok@one.test:443#same", "trojan://user@two.test:bad#bad",
		"trojan://user%XX@two.test:443#bad", "// comment", "trojan://ok@three.test:443#same",
		"vmess://" + base64.StdEncoding.EncodeToString([]byte("not json")),
		"tuic://private%FFvalue@four.test:443#ignored",
	}, "\r\n")
	for _, content := range []string{body, base64.StdEncoding.EncodeToString([]byte(body))} {
		nodes, err := NewShareURLParser().Parse([]byte(content))
		require.Len(t, nodes, 2)
		require.Equal(t, "same", nodes[0].Name)
		require.Equal(t, "same-01", nodes[1].Name)
		var rejected rejectedEntries
		require.ErrorAs(t, err, &rejected)
		var indexes []int
		for _, entry := range rejected {
			indexes = append(indexes, entry.index)
		}
		require.ElementsMatch(t, []int{4, 5, 8, 9}, indexes)
		require.NotContains(t, err.Error(), "private")
	}
}

func TestShareURLMultiPortDoesNotHideDroppedLine(t *testing.T) {
	input := "mierus://u:p@one.test?port=443&protocol=TCP&port=444&protocol=TCP#multi\ntrojan://bad@two.test:bad#bad"
	nodes, rejected, err := ParseForStorage(NewShareURLParser(), []byte(input), 23)
	require.NoError(t, err)
	require.Len(t, nodes, 2)
	require.Equal(t, 1, rejected)
}
