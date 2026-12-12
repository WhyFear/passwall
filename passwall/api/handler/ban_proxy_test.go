package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestBanProxyRequiresIDOrExplicitThreshold(t *testing.T) {
	router := gin.New()
	router.POST("/ban", BanProxy(context.Background(), &fakeProxyService{}))
	for body, status := range map[string]int{
		"null": 400, "{}": 400, `{"id":0}`: 400, `{"success_rate_threshold":null}`: 400,
		`{"success_rate_threshold":101}`: 400, `{"success_rate_threshold":0}`: 200, `{"id":12}`: 200,
	} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/ban", strings.NewReader(body)))
		require.Equal(t, status, rec.Code, body)
	}
}
