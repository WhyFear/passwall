package main

import (
	"bytes"
	"net/http"
	"testing"
	"time"

	"github.com/metacubex/mihomo/common/convert"
	mihomolog "github.com/metacubex/mihomo/log"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
)

func TestNewHTTPServerSetsBoundaryTimeouts(t *testing.T) {
	server := newHTTPServer(":0", http.NewServeMux())

	assert.Equal(t, 5*time.Second, server.ReadHeaderTimeout)
	assert.Zero(t, server.ReadTimeout)
	assert.Equal(t, 60*time.Second, server.WriteTimeout)
	assert.Equal(t, 60*time.Second, server.IdleTimeout)
	assert.Equal(t, 1<<20, server.MaxHeaderBytes)
}

func TestDependencyLoggingIsolated(t *testing.T) {
	defer mihomolog.SetLevel(mihomolog.Level())
	defer logrus.SetLevel(logrus.GetLevel())
	defer logrus.SetOutput(logrus.StandardLogger().Out)
	var out bytes.Buffer
	logrus.SetOutput(&out)
	configureLogging()
	_, _ = convert.ConvertsV2Ray([]byte("vless://credential-secret@example.test#missing-port"))
	logrus.Warn("safe summary")
	assert.NotContains(t, out.String(), "secret")
	assert.Contains(t, out.String(), "safe summary")
}
