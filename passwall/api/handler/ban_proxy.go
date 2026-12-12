package handler

import (
	"context"
	"net/http"

	"passwall/internal/service/proxy"

	"github.com/gin-gonic/gin"
	log "github.com/sirupsen/logrus"
)

type BanProxyReq struct {
	ID                     uint     `json:"id"`
	SuccessRateThreshold   *float64 `json:"success_rate_threshold" binding:"required_if=ID 0,omitempty,min=0,max=100"`
	DownloadSpeedThreshold int      `json:"download_speed_threshold"`
	UploadSpeedThreshold   int      `json:"upload_speed_threshold"`
	PingThreshold          int      `json:"ping_threshold"`
	TestTimes              int      `json:"test_times"`
}

func BanProxy(ctx context.Context, service proxy.ProxyService) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req BanProxyReq
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{
				"result":      "fail",
				"status_code": http.StatusBadRequest,
				"status_msg":  "Invalid request parameters",
			})
			return
		}
		serviceReq := proxy.BanProxyReq{
			ID:                     req.ID,
			DownloadSpeedThreshold: req.DownloadSpeedThreshold,
			UploadSpeedThreshold:   req.UploadSpeedThreshold,
			PingThreshold:          req.PingThreshold,
			TestTimes:              req.TestTimes,
		}
		if req.SuccessRateThreshold != nil {
			serviceReq.SuccessRateThreshold = *req.SuccessRateThreshold
		}
		go func() {
			if _, err := service.BanProxy(ctx, serviceReq); err != nil {
				log.Errorf("处理代理封禁请求失败：%T", err)
			}
		}()

		c.JSON(http.StatusOK, gin.H{
			"result":      "success",
			"status_code": http.StatusOK,
			"status_msg":  "操作成功",
		})
	}
}
