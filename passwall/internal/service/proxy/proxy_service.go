package proxy

import (
	"context"
	"fmt"
	"time"

	"passwall/internal/model"
	"passwall/internal/repository"
	"passwall/internal/service/task"

	log "github.com/sirupsen/logrus"
)

type BanProxyReq struct {
	ID                     uint
	SuccessRateThreshold   float64 // 成功率阈值，默认为0
	DownloadSpeedThreshold int     // 下载速度阈值，默认为0
	UploadSpeedThreshold   int     // 上传速度阈值，默认为0
	PingThreshold          int     // 延迟阈值，默认为0
	TestTimes              int     // 测速次数，默认为5
}

type ProxyService interface {
	GetProxyByID(id uint) (*model.Proxy, error)
	GetProxyCountsBySubscriptionIDs(subscriptionIDs []uint) (map[uint]repository.SubscriptionProxyCounts, error)
	GetProxiesByFilters(filters *repository.NodeFilter, sort string, sortOrder string, page int, pageSize int) ([]*model.Proxy, int64, error)
	GetProxyIDsAfter(afterID uint, limit int, testedSince time.Time) ([]uint, error)
	GetProxyByName(name string) (*model.Proxy, error)
	CreateProxy(proxy *model.Proxy) error
	BatchCreateProxies(proxies []*model.Proxy) error
	GetTypes() ([]string, error)
	PinProxy(id uint, pin bool) error
	BanProxy(ctx context.Context, req BanProxyReq) (int64, error)
}

type DefaultProxyService struct {
	proxyRepo            repository.ProxyRepository
	speedTestHistoryRepo repository.SpeedTestHistoryRepository
	taskManager          task.TaskManager
}

func NewProxyService(proxyRepo repository.ProxyRepository,
	speedtestRepo repository.SpeedTestHistoryRepository,
	taskManager task.TaskManager) ProxyService {
	return &DefaultProxyService{
		proxyRepo:            proxyRepo,
		speedTestHistoryRepo: speedtestRepo,
		taskManager:          taskManager,
	}
}

func (s *DefaultProxyService) GetProxyByID(id uint) (*model.Proxy, error) {
	return s.proxyRepo.FindByID(id)
}

func (s *DefaultProxyService) GetProxyCountsBySubscriptionIDs(subscriptionIDs []uint) (map[uint]repository.SubscriptionProxyCounts, error) {
	return s.proxyRepo.CountBySubscriptionIDs(subscriptionIDs)
}

func (s *DefaultProxyService) GetProxiesByFilters(filters *repository.NodeFilter, sort string, sortOrder string, page int, pageSize int) ([]*model.Proxy, int64, error) {
	// 构建查询参数
	pageQuery := repository.PageQuery{
		Filters: filters,
	}

	pageQuery.OrderBy = buildProxyOrderBy(sort, sortOrder)
	// 限制返回的页数
	if page > 0 {
		pageQuery.Page = page
	} else {
		pageQuery.Page = 1
	}

	// 限制返回的代理数量
	if pageSize > 0 {
		pageQuery.PageSize = pageSize
	} else {
		pageQuery.PageSize = 10000
	}

	// 执行查询
	queryResult, err := s.proxyRepo.FindPage(pageQuery)
	if err != nil {
		return nil, 0, err
	}
	return queryResult.Items, queryResult.Total, err
}

func (s *DefaultProxyService) GetProxyIDsAfter(afterID uint, limit int, testedSince time.Time) ([]uint, error) {
	return s.proxyRepo.FindIDsAfter(afterID, limit, testedSince)
}

func buildProxyOrderBy(sort string, sortOrder string) string {
	allowedSortFields := map[string]bool{
		"id":               true,
		"download_speed":   true,
		"upload_speed":     true,
		"ping":             true,
		"latest_test_time": true,
		"created_at":       true,
		"updated_at":       true,
	}
	if !allowedSortFields[sort] {
		sort = "download_speed"
		sortOrder = "descend"
	}
	direction := "DESC"
	if sortOrder == "ascend" || sortOrder == "asc" {
		direction = "ASC"
	}
	return "pinned desc," + sort + " " + direction
}

func (s *DefaultProxyService) GetProxyByName(name string) (*model.Proxy, error) {
	return s.proxyRepo.FindByName(name)
}

func (s *DefaultProxyService) CreateProxy(proxy *model.Proxy) error {
	err := s.proxyRepo.Create(proxy)
	if err != nil {
		return err
	}
	return nil
}

func (s *DefaultProxyService) BatchCreateProxies(proxies []*model.Proxy) error {
	err := s.proxyRepo.BatchCreate(proxies)
	if err != nil {
		return err
	}
	return nil
}

func (s *DefaultProxyService) GetTypes() ([]string, error) {
	var types []string
	err := s.proxyRepo.GetTypes(&types)
	return types, err
}
func (s *DefaultProxyService) PinProxy(id uint, pin bool) error {
	return s.proxyRepo.PinProxy(id, pin)
}

func (s *DefaultProxyService) BanProxy(ctx context.Context, req BanProxyReq) (int64, error) {
	run, started := task.StartRunWithSpec(ctx, s.taskManager, task.GlobalSpec(task.TaskTypeBanProxy, 0))
	if !started {
		return 0, task.ErrTaskConflict
	}
	defer run.FinishWithContextMessage("")
	ctx = run.Context()
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if req.ID > 0 {
		node, err := s.proxyRepo.FindByID(req.ID)
		if err != nil {
			return 0, err
		}
		if node == nil {
			return 0, fmt.Errorf("proxy %d not found", req.ID)
		}
		if node.Status == model.ProxyStatusBanned {
			return 0, nil
		}
		node.Status = model.ProxyStatusBanned
		if err := s.proxyRepo.UpdateProxyStatus(node); err != nil {
			return 0, err
		}
		return 1, nil
	}
	if req.SuccessRateThreshold < 0 || req.SuccessRateThreshold > 100 {
		return 0, fmt.Errorf("invalid success rate threshold")
	}
	if req.TestTimes <= 0 {
		req.TestTimes = 5
	}
	allProxies, err := s.proxyRepo.FindAll()
	if err != nil {
		return 0, err
	}
	run.UpdateTotal(len(allProxies))
	var ids []uint
	for _, node := range allProxies {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		histories, err := s.speedTestHistoryRepo.FindByProxyID(node.ID, repository.PageQuery{Page: 1, PageSize: req.TestTimes})
		if err != nil {
			return 0, fmt.Errorf("read history for proxy %d: %w", node.ID, err)
		}
		run.IncrementProgress("")
		if len(histories.Items) < req.TestTimes {
			continue
		}
		successes := 0
		for _, h := range histories.Items {
			if speedTestMeetsThresholds(h, req) {
				successes++
			}
		}
		if successRateAtOrBelowThreshold(successes, req.TestTimes, req.SuccessRateThreshold) {
			ids = append(ids, node.ID)
		}
	}
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	updated, err := s.proxyRepo.BatchUpdateProxyStatus(ctx, ids, model.ProxyStatusBanned)
	if err != nil {
		return 0, err
	}
	log.Infof("批量封禁完成，检查 %d 个，命中 %d 个，实际封禁 %d 个", len(allProxies), len(ids), updated)
	return updated, nil
}

func successRateAtOrBelowThreshold(successCount, total int, threshold float64) bool {
	return total > 0 && float64(successCount)*100/float64(total) <= threshold
}

func speedTestMeetsThresholds(history *model.SpeedTestHistory, req BanProxyReq) bool {
	return history.DownloadSpeed > 0 &&
		(req.DownloadSpeedThreshold <= 0 || history.DownloadSpeed >= req.DownloadSpeedThreshold) &&
		(req.UploadSpeedThreshold <= 0 || history.UploadSpeed >= req.UploadSpeedThreshold) &&
		(req.PingThreshold <= 0 || history.Ping > 0 && history.Ping <= req.PingThreshold)
}
