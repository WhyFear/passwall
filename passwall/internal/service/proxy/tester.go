package proxy

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"passwall/internal/adapter/speedtester"
	"passwall/internal/model"
	"passwall/internal/repository"
	"passwall/internal/service/task"

	log "github.com/sirupsen/logrus"
	"golang.org/x/sync/errgroup"
)

// TestRequest 测试代理请求
type TestRequest struct {
	ProxyIDs   []int64                // 指定要测试的代理ID列表
	Filters    *repository.NodeFilter // 筛选条件
	Concurrent int                    // 并发数
}

// Tester 代理测试服务接口
type Tester interface {
	// TestProxy 测试单个代理
	TestProxy(ctx context.Context, proxy *model.Proxy) (*model.SpeedTestResult, error)

	// TestProxies 批量测试代理
	TestProxies(ctx context.Context, request *TestRequest, async bool) error
}

// testerImpl 代理测试服务实现
type testerImpl struct {
	proxyRepo            repository.ProxyRepository
	speedTestHistoryRepo repository.SpeedTestHistoryRepository
	speedTesterFactory   speedtester.SpeedTesterFactory
	taskManager          task.TaskManager
}

// NewTester 创建代理测试服务
func NewTester(
	proxyRepo repository.ProxyRepository,
	speedTestHistoryRepo repository.SpeedTestHistoryRepository,
	speedTesterFactory speedtester.SpeedTesterFactory,
	taskManager task.TaskManager,
) Tester {
	return &testerImpl{
		proxyRepo:            proxyRepo,
		speedTestHistoryRepo: speedTestHistoryRepo,
		speedTesterFactory:   speedTesterFactory,
		taskManager:          taskManager,
	}
}

// TestProxy 测试单个代理
func (t *testerImpl) TestProxy(ctx context.Context, proxy *model.Proxy) (*model.SpeedTestResult, error) {
	if proxy == nil {
		return nil, fmt.Errorf("代理对象不能为空")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	// 获取速度测试器
	tester, err := t.speedTesterFactory.GetSpeedTester(proxy.Type)
	if err != nil || tester == nil {
		return nil, speedtester.ErrUnsupported
	}

	// 测试代理
	result, err := tester.Test(ctx, proxy)
	if err != nil {
		return nil, err
	}

	// 检查结果
	if result == nil {
		return nil, speedtester.ErrInvalidConfig
	}

	return result, nil
}

// TestProxies 批量测试代理
func (t *testerImpl) TestProxies(ctx context.Context, request *TestRequest, async bool) error {
	if request == nil {
		return fmt.Errorf("请求参数不能为空")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	// 开始任务：单代理使用资源级任务，批量/筛选使用全局任务
	spec := task.GlobalSpec(task.TaskTypeSpeedTest, 0)
	if len(request.ProxyIDs) == 1 {
		spec.ResourceID = uint(request.ProxyIDs[0])
		for j := range spec.Accesses {
			spec.Accesses[j].ResourceID = spec.ResourceID
		}
	}
	taskRun, started := task.StartRunWithSpec(ctx, t.taskManager, spec)
	if !started {
		return task.ErrTaskConflict
	}

	// Claim access before reading so a concurrent ban cannot be undone by stale results.
	handedOff := false
	defer func() {
		if !handedOff {
			taskRun.FinishWithContextMessage("")
		}
	}()
	ctx = taskRun.Context()
	if ctx.Err() != nil {
		return ctx.Err()
	}

	// 根据请求参数获取需要测试的代理
	var proxies []*model.Proxy
	var err error

	if len(request.ProxyIDs) > 0 {
		// 如果指定了代理ID列表，则测试这些代理
		proxies = make([]*model.Proxy, 0, len(request.ProxyIDs))
		for _, id := range request.ProxyIDs {
			proxy, err := t.proxyRepo.FindByID(uint(id))
			if err != nil {
				return fmt.Errorf("获取代理失败[ID:%d]: %w", id, err)
			}
			if proxy != nil && proxy.Status != model.ProxyStatusBanned {
				proxies = append(proxies, proxy)
			}
		}
	} else if request.Filters != nil {
		// 如果指定了筛选条件，则根据条件筛选代理
		proxies, err = t.proxyRepo.FindByFilter(request.Filters)
		if err != nil {
			return fmt.Errorf("筛选代理失败: %w", err)
		}
	} else {
		// 如果既没有指定ID也没有指定筛选条件，则获取所有代理
		proxies, err = t.proxyRepo.FindAll()
		if err != nil {
			return fmt.Errorf("获取所有代理失败: %w", err)
		}
	}

	// 如果没有代理需要测试，直接返回
	if len(proxies) == 0 {
		log.Infof("没有找到需要测试的代理")
		return nil
	}

	taskRun.UpdateTotal(len(proxies))
	// 设置并发数
	concurrent := request.Concurrent
	if concurrent <= 0 {
		concurrent = 5 // 默认并发数
	}

	if async {
		handedOff = true
		go t.runTests(taskRun, proxies, concurrent)
		return nil
	}
	return t.runTests(taskRun, proxies, concurrent)
}

func (t *testerImpl) runTests(run *task.TaskRun, proxies []*model.Proxy, concurrent int) (err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("speed test panic")
		}
		message := ""
		if err != nil {
			message = err.Error()
			log.Warnf("测速任务异常: %s", message)
		}
		run.FinishWithContextMessage(message)
	}()
	ctx := run.Context()
	var failures, skipped atomic.Int32
	var group errgroup.Group
	group.SetLimit(concurrent)
	for _, p := range proxies {
		if ctx.Err() != nil {
			break
		}
		group.Go(func() error {
			if ctx.Err() != nil {
				return nil
			}
			defer run.IncrementProgress("")
			if err := t.testProxyAndUpdateDB(ctx, p); err != nil && ctx.Err() == nil {
				if errors.Is(err, speedtester.ErrUnsupported) || errors.Is(err, speedtester.ErrInvalidConfig) {
					skipped.Add(1)
				} else {
					failures.Add(1)
				}
				log.Warnf("测速跳过或写入失败[代理ID:%d]: %s", p.ID, err)
			}
			return nil
		})
	}
	_ = group.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if failed, omitted := int(failures.Load()), int(skipped.Load()); failed+omitted > 0 {
		return &task.BatchError{Failed: failed, Skipped: omitted, Total: len(proxies)}
	}
	return nil
}

func (t *testerImpl) testProxyAndUpdateDB(ctx context.Context, p *model.Proxy) (retErr error) {
	defer func() {
		if recover() != nil {
			retErr = errors.New("speed tester panic")
		}
	}()
	testTime := time.Now()
	result, err := t.TestProxy(ctx, p)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	switch {
	case errors.Is(err, speedtester.ErrUnsupported):
		return speedtester.ErrUnsupported
	case errors.Is(err, speedtester.ErrInvalidConfig):
		return speedtester.ErrInvalidConfig
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return context.Canceled
	case err != nil:
		result = &model.SpeedTestResult{}
	}
	status := model.ProxyStatusOK
	if result.DownloadSpeed <= 0 {
		status = model.ProxyStatusFailed
	}
	history := &model.SpeedTestHistory{
		ProxyID: p.ID, Ping: result.Ping, DownloadSpeed: result.DownloadSpeed, UploadSpeed: result.UploadSpeed,
		TestTime: testTime, CreatedAt: time.Now(),
	}
	if err := t.speedTestHistoryRepo.SaveSpeedTestResult(ctx, history, status); err != nil {
		return fmt.Errorf("save speed test result: %T", err)
	}
	log.Debugf("测速[代理ID:%d] Ping=%dms, 下载=%v, 上传=%v", p.ID, result.Ping, formatSpeed(result.DownloadSpeed), formatSpeed(result.UploadSpeed))
	return nil
}

// formatSpeed 格式化速度
func formatSpeed(bytesPerSecond int) string {
	units := []string{"B/s", "KB/s", "MB/s", "GB/s", "TB/s"}
	unit := 0
	speed := float64(bytesPerSecond)
	for speed >= 1024 && unit < len(units)-1 {
		speed /= 1024
		unit++
	}
	return fmt.Sprintf("%.2f%s", speed, units[unit])
}
