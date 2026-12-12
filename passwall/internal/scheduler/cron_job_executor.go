package scheduler

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"passwall/config"
	"passwall/internal/model"
	"passwall/internal/repository"
	"passwall/internal/service"
	"passwall/internal/service/proxy"
	"passwall/internal/service/task"
	"passwall/internal/util"

	log "github.com/sirupsen/logrus"
)

type cronJobExecutor struct {
	retryTimeout    time.Duration
	taskManager     task.TaskManager
	proxyTester     proxy.Tester
	proxyService    proxy.ProxyService
	ipDetectService service.IPDetectorService
	webhookClient   *util.WebhookClient
}

func newCronJobExecutor(
	taskManager task.TaskManager,
	proxyTester proxy.Tester,
	proxyService proxy.ProxyService,
	ipDetectService service.IPDetectorService,
) *cronJobExecutor {
	return &cronJobExecutor{
		retryTimeout:    15 * time.Minute,
		taskManager:     taskManager,
		proxyTester:     proxyTester,
		proxyService:    proxyService,
		ipDetectService: ipDetectService,
		webhookClient:   util.NewWebhookClient(),
	}
}

type jobResult struct {
	Status   string                   `json:"status"`
	Steps    map[task.TaskType]string `json:"steps"`
	Retried  bool                     `json:"retried"`
	Banned   int64                    `json:"banned"`
	Webhooks []util.WebhookResult     `json:"webhooks,omitempty"`
}

func stepStatus(err error) string {
	var batch *task.BatchError
	switch {
	case err == nil:
		return "success"
	case task.IsConflictError(err):
		return "conflict"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "canceled"
	case errors.As(err, &batch) && batch.Failed+batch.Skipped < batch.Total:
		return "partial"
	default:
		return "failed"
	}
}

func (e *cronJobExecutor) Execute(ctx context.Context, job config.CronJob) (result jobResult) {
	result.Steps = make(map[task.TaskType]string)
	var current task.TaskType
	defer func() {
		if r := recover(); r != nil {
			result.Status = "failed"
			if current != "" {
				result.Steps[current] = "failed"
			}
			log.Errorf("Job %q panic: %T", job.Name, r)
		}
		log.Infof("Job %q status=%s steps=%v retried=%t banned=%d", job.Name, result.Status, result.Steps, result.Retried, result.Banned)
	}()
	// Keep the wait inside cron's SkipIfStillRunning guard. Only the blocked step is retried.
	attempt := func(kind task.TaskType, fn func() error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := fn()
		if !task.IsConflictError(err) || result.Retried {
			return err
		}
		log.Warnf("Job %q waiting for %s", job.Name, kind)
		wait, cancel := context.WithTimeout(ctx, e.retryTimeout)
		defer cancel()
		if waitErr := e.taskManager.WaitForAccess(wait, task.GlobalSpec(kind, 0)); waitErr != nil {
			if errors.Is(waitErr, context.DeadlineExceeded) {
				return err
			}
			return waitErr
		}
		result.Retried = true
		return fn()
	}
	succeeded := func(err error) bool {
		result.Status = stepStatus(err)
		result.Steps[current] = result.Status
		current = ""
		return result.Status == "success"
	}
	if job.TestProxy.Enable {
		current = task.TaskTypeSpeedTest
		err := attempt(current, func() error {
			return e.proxyTester.TestProxies(ctx, &proxy.TestRequest{
				Filters:    buildProxyFilter(job.TestProxy.Status),
				Concurrent: withDefault(job.TestProxy.Concurrent, 5),
			}, false)
		})
		if !succeeded(err) {
			// Local skips add no history. The ban job still uses the existing window for every node.
			var batch *task.BatchError
			if !errors.As(err, &batch) || batch.Failed != 0 || batch.Skipped == 0 {
				return
			}
		}
	}
	if job.AutoBan.Enable {
		current = task.TaskTypeBanProxy
		err := attempt(current, func() error {
			var err error
			result.Banned, err = e.proxyService.BanProxy(ctx, proxy.BanProxyReq{
				SuccessRateThreshold:   job.AutoBan.SuccessRateThreshold,
				DownloadSpeedThreshold: job.AutoBan.DownloadSpeedThreshold,
				UploadSpeedThreshold:   job.AutoBan.UploadSpeedThreshold,
				PingThreshold:          job.AutoBan.PingThreshold,
				TestTimes:              withDefault(job.AutoBan.TestTimes, 5),
			})
			return err
		})
		if !succeeded(err) {
			return
		}
	}
	if job.IPCheck.Enable {
		current = task.TaskTypeCheckIp
		if !succeeded(e.executeIPCheck(ctx, job.IPCheck, attempt)) {
			return
		}
	}
	if status := result.Steps[task.TaskTypeSpeedTest]; status != "" && status != "success" {
		result.Status = status
		return
	}
	failed := 0
	for j, hook := range job.Webhook {
		if ctx.Err() != nil {
			break
		}
		receipt := e.webhookClient.Send(ctx, hook, nil)
		receipt.Target = j + 1
		result.Webhooks = append(result.Webhooks, receipt)
		log.Infof("Job %q webhook #%d stage=%s http_status=%d", job.Name, receipt.Target, receipt.Stage, receipt.Status)
		if !receipt.Success() {
			failed++
		}
	}
	result.Status = "success"
	if ctx.Err() != nil {
		result.Status = "canceled"
	} else if failed > 0 {
		result.Status = stepStatus(&task.BatchError{Failed: failed, Total: len(job.Webhook)})
	}
	return
}

func (e *cronJobExecutor) executeIPCheck(ctx context.Context, cfg config.IPCheckConfig, attempt func(task.TaskType, func() error) error) error {
	var since time.Time
	if !cfg.Refresh {
		since = time.Now().Add(-24 * time.Hour)
	}
	var failures task.BatchError
	for afterID := uint(0); ; {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		ids, err := e.proxyService.GetProxyIDsAfter(afterID, schedulerBatchSize, since)
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			break
		}
		var attempted int
		err = attempt(task.TaskTypeCheckIp, func() error {
			var detectErr error
			attempted, detectErr = e.ipDetectService.DetectScheduled(ctx, &service.BatchIPDetectorReq{
				ProxyIDList: ids, Enabled: true, IPInfoEnable: cfg.IPInfo.Enable, APPUnlockEnable: cfg.AppUnlock.Enable,
				Refresh: cfg.Refresh, Concurrent: cfg.Concurrent,
			})
			return detectErr
		})
		if err != nil {
			var batch *task.BatchError
			if !errors.As(err, &batch) {
				return err
			}
			failures.Failed += batch.Failed
			failures.Total += batch.Total
		} else {
			failures.Total += attempted
		}
		if len(ids) < schedulerBatchSize {
			break
		}
		afterID = ids[len(ids)-1]
	}
	if failures.Failed > 0 {
		return &failures
	}
	return nil
}

func buildProxyFilter(statusText string) *repository.NodeFilter {
	if statusText == "" {
		return nil
	}
	statusStrList := strings.Split(statusText, ",")
	statusList := make([]model.ProxyStatus, 0, len(statusStrList))
	for _, statusStr := range statusStrList {
		status, err := strconv.Atoi(statusStr)
		if err != nil {
			log.Errorf("Failed to convert status string to int: %T", err)
			continue
		}
		statusList = append(statusList, model.ProxyStatus(status))
	}
	if len(statusList) == 0 {
		return nil
	}
	return &repository.NodeFilter{Status: statusList}
}

func withDefault(value int, fallback int) int {
	if value == 0 {
		return fallback
	}
	return value
}
