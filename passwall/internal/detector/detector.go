package detector

import (
	"context"
	"errors"
	"passwall/config"
	"passwall/internal/detector/ipbaseinfo"
	"passwall/internal/detector/ipinfo"
	"passwall/internal/detector/unlockchecker"
	"passwall/internal/model"

	"golang.org/x/sync/errgroup"
)

type DetectionResult struct {
	BaseInfo        *ipbaseinfo.IPBaseInfo
	IPInfoResultMap map[string][]*ipinfo.IPInfoResult
	UnlockResult    []*unlockchecker.CheckResult
}

type DetectorManager struct {
	ipInfoManager      *ipinfo.RiskManager
	unlockCheckManager *unlockchecker.UnlockCheckManager
}

func NewDetectorManager(cfg config.Config) *DetectorManager {
	ipInfoFactory := ipinfo.NewRiskFactory()
	ipInfoFactory.RegisterIPInfoDetector(ipinfo.DetectorIPAPI, ipinfo.NewIPAPIRiskDetector())
	ipInfoFactory.RegisterIPInfoDetector(ipinfo.DetectorNodeGet, ipinfo.NewNodeGetRiskDetector())
	ipInfoFactory.RegisterIPInfoDetector(ipinfo.DetectorDBIP, ipinfo.NewDBIPRiskDetector())
	if cfg.IPCheck.IPInfo.Scamalytics.User != "" && cfg.IPCheck.IPInfo.Scamalytics.APIKey != "" {
		ipInfoFactory.RegisterIPInfoDetector(ipinfo.DetectorScamalytics, ipinfo.NewScamalyticsRiskDetector(cfg.IPCheck.IPInfo.Scamalytics))
	}

	unlockFactory := unlockchecker.NewUnlockCheckFactory()
	unlockFactory.RegisterUnlockChecker(unlockchecker.Claude, unlockchecker.NewClaudeChecker())
	unlockFactory.RegisterUnlockChecker(unlockchecker.DisneyPlus, unlockchecker.NewDisneyPlusChecker())
	unlockFactory.RegisterUnlockChecker(unlockchecker.Gemini, unlockchecker.NewGeminiChecker())
	unlockFactory.RegisterUnlockChecker(unlockchecker.Netflix, unlockchecker.NewNetflixUnlockCheck())
	unlockFactory.RegisterUnlockChecker(unlockchecker.OpenAI, unlockchecker.NewOpenAIUnlockCheck())
	unlockFactory.RegisterUnlockChecker(unlockchecker.PrimeVideo, unlockchecker.NewPrimeVideoUnlockCheck())
	unlockFactory.RegisterUnlockChecker(unlockchecker.Spotify, unlockchecker.NewSpotifyUnlockCheck())
	unlockFactory.RegisterUnlockChecker(unlockchecker.TikTok, unlockchecker.NewTikTokUnlockCheck())
	unlockFactory.RegisterUnlockChecker(unlockchecker.YouTubePremium, unlockchecker.NewYoutubePremiumCheck())

	return &DetectorManager{
		ipInfoManager:      ipinfo.NewRiskManager(ipInfoFactory),
		unlockCheckManager: unlockchecker.NewUnlockCheckManager(unlockFactory),
	}
}

func (dm *DetectorManager) DetectAll(ctx context.Context, ipProxy *model.IPProxy, ipInfoEnabled bool, unlockEnable bool) (*DetectionResult, error) {
	if ipProxy == nil {
		return nil, errors.New("ipProxy is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	var baseInfo *ipbaseinfo.IPBaseInfo
	var err error
	if ipProxy.IPV4 == "" && ipProxy.IPV6 == "" {
		// 第一步：获取基础IP信息（强依赖）
		baseInfo, err = ipbaseinfo.GetProxyIPWithContext(ctx, ipProxy.ProxyClient)
		if err != nil {
			return nil, err
		}
		if baseInfo.IPV4 == "" && baseInfo.IPV6 == "" {
			return nil, errors.New("both IPV4 and IPV6 are empty, maybe the proxy is not working")
		}
		if baseInfo.IPV4 != "" {
			ipProxy.IPV4 = baseInfo.IPV4
		}
		if baseInfo.IPV6 != "" {
			ipProxy.IPV6 = baseInfo.IPV6
		}
	}
	// 特判，如果ipProxy有ip地址，但是baseInfo没有ip地址，那么就用ipProxy的ip地址
	if baseInfo == nil {
		baseInfo = &ipbaseinfo.IPBaseInfo{}
		if ipProxy.IPV4 != "" {
			baseInfo.IPV4 = ipProxy.IPV4
		}
		if ipProxy.IPV6 != "" {
			baseInfo.IPV6 = ipProxy.IPV6
		}
	}

	// 第二步：并发执行IP信息检测和解锁检测
	var ipInfoResultMap map[string][]*ipinfo.IPInfoResult
	var unlockResult []*unlockchecker.CheckResult

	// Keep successful results even when another check fails.
	var group errgroup.Group
	if ipInfoEnabled {
		ipInfoResultMap = make(map[string][]*ipinfo.IPInfoResult)
		group.Go(func() error {
			var detectErr error
			for _, ip := range []string{ipProxy.IPV4, ipProxy.IPV6} {
				if ip == "" {
					continue
				}
				target := *ipProxy
				target.IP = ip
				results, err := dm.ipInfoManager.DetectByAll(ctx, &target)
				ipInfoResultMap[ip] = results
				if err != nil {
					detectErr = err
				}
			}
			return detectErr
		})
	}
	if unlockEnable {
		group.Go(func() error {
			var checkErr error
			unlockResult, checkErr = dm.unlockCheckManager.CheckByAll(ctx, ipProxy)
			return checkErr
		})
	}
	err = group.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	return &DetectionResult{
		BaseInfo:        baseInfo,
		IPInfoResultMap: ipInfoResultMap,
		UnlockResult:    unlockResult,
	}, err
}
