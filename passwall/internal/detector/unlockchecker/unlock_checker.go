package unlockchecker

import (
	"context"
	"passwall/internal/model"
)

type application string

const (
	TikTok         application = "TikTok"
	DisneyPlus     application = "DisneyPlus"
	Netflix        application = "Netflix"
	YouTubePremium application = "YouTubePremium"
	PrimeVideo     application = "PrimeVideo"
	Spotify        application = "Spotify"
	OpenAI         application = "OpenAI"
	Gemini         application = "Gemini"
	Claude         application = "Claude"
)

func SupportedApplications() []string {
	return []string{
		string(TikTok),
		string(DisneyPlus),
		string(Netflix),
		string(YouTubePremium),
		string(PrimeVideo),
		string(Spotify),
		string(OpenAI),
		string(Gemini),
		string(Claude),
	}
}

type checkStatus string

const (
	CheckStatusFail      checkStatus = "fail"
	CheckStatusUnlock    checkStatus = "unlock"
	CheckStatusForbidden checkStatus = "forbidden"
	CheckStatusRateLimit checkStatus = "rateLimit"
)

type CheckResult struct {
	APPName application // 服务商
	Status  checkStatus // 状态
	Region  string      // 区域
}

type UnlockCheck interface {
	Check(ctx context.Context, ipProxy *model.IPProxy) *CheckResult
}

type UnlockCheckFactory interface {
	RegisterUnlockChecker(detectorName application, checker UnlockCheck)
	GetUnlockChecker(detectorName application) (UnlockCheck, error)
	GetAllUnlockCheckers(known map[string]bool) []UnlockCheck
}

func canceledCheckResult(app application) *CheckResult {
	return &CheckResult{
		APPName: app,
		Status:  CheckStatusFail,
	}
}
