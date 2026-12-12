package scheduler

import (
	"context"
	"errors"
	"fmt"
	"passwall/internal/model"
	"passwall/internal/service"
	"passwall/internal/service/proxy"
	"passwall/internal/service/task"
	"passwall/internal/util"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/robfig/cron/v3"
	log "github.com/sirupsen/logrus"

	"passwall/config"
)

// Scheduler 定时任务调度器
type Scheduler struct {
	globalJobs      map[string]*scheduledCronJob
	lastRuns        map[string]jobResult
	cron            *cron.Cron
	reloadMutex     sync.Mutex
	jobMutex        sync.Mutex
	isRunning       bool
	stopContext     context.Context
	taskManager     task.TaskManager
	proxyTester     proxy.Tester
	subsManager     proxy.SubscriptionManager
	proxyService    proxy.ProxyService
	ipDetectService service.IPDetectorService
	jobIDs          map[string]cron.EntryID // 存储任务ID，用于更新
	jobExecutor     *cronJobExecutor

	configMutex   sync.RWMutex
	customConfigs map[uint]*model.SubscriptionConfig
	sysConfig     config.Config
}

type scheduledCronJob struct {
	spec    config.CronJob
	ctx     context.Context
	cancel  context.CancelFunc
	running sync.Mutex
}

type schedulerCandidate struct {
	globalJobs    map[string]*scheduledCronJob
	cron          *cron.Cron
	entryNames    map[cron.EntryID]string
	customConfigs map[uint]*model.SubscriptionConfig
}

const schedulerBatchSize = 500

// NewScheduler 创建调度器
func NewScheduler() *Scheduler {
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	return &Scheduler{
		cron:          newCron(),
		lastRuns:      make(map[string]jobResult),
		isRunning:     false,
		stopContext:   stopped,
		jobIDs:        make(map[string]cron.EntryID),
		customConfigs: make(map[uint]*model.SubscriptionConfig),
	}
}

func newCron() *cron.Cron {
	return cron.New(cron.WithSeconds(), cron.WithChain(
		cron.SkipIfStillRunning(cron.DefaultLogger),
		cron.Recover(cron.DefaultLogger),
	))
}

// SetServices 设置服务
func (s *Scheduler) SetServices(taskManager task.TaskManager,
	proxyTester proxy.Tester,
	subsManager proxy.SubscriptionManager,
	proxyService proxy.ProxyService,
	ipDetectService service.IPDetectorService,
) {
	s.taskManager = taskManager
	s.proxyTester = proxyTester
	s.subsManager = subsManager
	s.proxyService = proxyService
	s.ipDetectService = ipDetectService
	s.jobExecutor = newCronJobExecutor(taskManager, proxyTester, proxyService, ipDetectService)
}

// UpdateSubscriptionJob 更新订阅任务
func (s *Scheduler) UpdateSubscriptionJob(subID uint) error {
	s.reloadMutex.Lock()
	defer s.reloadMutex.Unlock()
	s.jobMutex.Lock()
	running := s.isRunning
	s.jobMutex.Unlock()
	if !running {
		return errors.New("scheduler is stopped")
	}

	subscription, err := s.subsManager.GetSubscriptionByID(subID)
	if err != nil {
		return err
	}

	s.configMutex.Lock()
	defer s.configMutex.Unlock()

	// 1. 获取最新配置
	subscriptionConfig, err := s.subsManager.GetSubscriptionConfig(subID)
	if err != nil {
		return err
	}
	if subscription == nil || subscription.Status == model.SubscriptionStatusDeleted {
		subscriptionConfig = nil
	} else if subscriptionConfig != nil {
		cfgCopy := *subscriptionConfig
		subscriptionConfig = &cfgCopy
	}
	if subscriptionConfig != nil && subscriptionConfig.AutoUpdate && strings.TrimSpace(subscriptionConfig.UpdateInterval) == "" {
		return errors.New("subscription update interval is empty")
	}

	jobName := "sub_update_" + strconv.FormatUint(uint64(subID), 10)
	var newEntryID cron.EntryID
	if subscriptionConfig != nil && subscriptionConfig.AutoUpdate && subscriptionConfig.UpdateInterval != "" {
		newEntryID, err = addCustomSubJob(s.cron, s.subsManager, subID, subscriptionConfig, s.sysConfig.Proxy)
		if err != nil {
			return fmt.Errorf("add custom subscription job %s: %w", jobName, err)
		}
	}

	// 2. 更新内存映射
	if subscriptionConfig != nil {
		s.customConfigs[subID] = subscriptionConfig
	} else {
		delete(s.customConfigs, subID)
	}

	// 3. 处理 Cron 任务
	s.jobMutex.Lock()
	defer s.jobMutex.Unlock()

	// 先移除旧任务（如果存在）
	if entryID, exists := s.jobIDs[jobName]; exists {
		s.cron.Remove(entryID)
		delete(s.jobIDs, jobName)
		log.Infof("Removed custom subscription update job %s", jobName)
	}

	// 如果有自定义配置且开启了自动更新，添加新任务
	if newEntryID != 0 {
		s.jobIDs[jobName] = newEntryID
		log.Infof("Added custom subscription update job %s with schedule %s", jobName, subscriptionConfig.UpdateInterval)
	}
	return nil
}

// Validate 验证完整候选调度配置，不替换当前运行态。
func (s *Scheduler) Validate(sysConfig config.Config) error {
	s.reloadMutex.Lock()
	defer s.reloadMutex.Unlock()
	_, err := s.buildCandidate(sysConfig)
	return err
}

// Init 启动调度器
func (s *Scheduler) Init(sysConfig config.Config) error {
	s.reloadMutex.Lock()
	defer s.reloadMutex.Unlock()

	sysConfig.WebhookPrivateTargets = append([]config.WebhookPrivateTarget(nil), sysConfig.WebhookPrivateTargets...)
	for i, target := range sysConfig.WebhookPrivateTargets {
		sysConfig.WebhookPrivateTargets[i].IPs = slices.Clone(target.IPs)
	}
	candidate, err := s.buildCandidate(sysConfig)
	if err != nil {
		return err
	}

	// 先取消所有已撤销的任务，再等待退出。此时不能持有任务写结果所需的 jobMutex。
	keep := s.unchangedJobs(sysConfig, candidate)
	for name, old := range s.globalJobs {
		if !keep[name] {
			old.cancel()
		}
	}
	for name, old := range s.globalJobs {
		if keep[name] {
			candidate.globalJobs[name] = old
		} else {
			old.running.Lock()
			old.running.Unlock()
		}
	}

	s.jobMutex.Lock()
	defer s.jobMutex.Unlock()
	for name, id := range s.jobIDs {
		if !keep[name] {
			s.cron.Remove(id)
			delete(s.jobIDs, name)
			delete(s.lastRuns, name)
		}
	}
	s.configMutex.Lock()
	s.customConfigs = candidate.customConfigs
	s.sysConfig = sysConfig
	s.configMutex.Unlock()
	s.globalJobs = candidate.globalJobs
	for _, entry := range candidate.cron.Entries() {
		name := candidate.entryNames[entry.ID]
		if keep[name] {
			continue
		}
		if job := s.globalJobs[name]; job != nil {
			job.ctx, job.cancel = context.WithCancel(context.Background())
		}
		s.jobIDs[name] = s.cron.Schedule(entry.Schedule, entry.Job)
	}
	s.cron.Start()
	s.isRunning = true
	s.stopContext = nil
	return nil
}

// 复用原 cron entry 才能保留防重入锁、执行时间和上次结果。
func (s *Scheduler) unchangedJobs(cfg config.Config, next *schedulerCandidate) map[string]bool {
	keep := make(map[string]bool)
	if !s.isRunning {
		<-s.stopContext.Done()
		return keep
	}
	sameTargets := reflect.DeepEqual(s.sysConfig.WebhookPrivateTargets, cfg.WebhookPrivateTargets)
	for name, job := range next.globalJobs {
		old := s.globalJobs[name]
		keep[name] = old != nil && reflect.DeepEqual(old.spec, job.spec) && (len(job.spec.Webhook) == 0 || sameTargets)
	}
	sameProxy := s.sysConfig.Proxy == cfg.Proxy
	keep["default_sub_update"] = s.sysConfig.DefaultSub == cfg.DefaultSub && (!cfg.DefaultSub.UseProxy || sameProxy)
	for id, sub := range next.customConfigs {
		old := s.customConfigs[id]
		keep["sub_update_"+strconv.FormatUint(uint64(id), 10)] = old != nil &&
			old.AutoUpdate == sub.AutoUpdate && old.UpdateInterval == sub.UpdateInterval &&
			old.UseProxy == sub.UseProxy && (!sub.UseProxy || sameProxy)
	}
	return keep
}

func (s *Scheduler) buildCandidate(sysConfig config.Config) (*schedulerCandidate, error) {
	if s.jobExecutor == nil || s.subsManager == nil {
		return nil, errors.New("scheduler services are not set")
	}

	candidate := &schedulerCandidate{
		globalJobs:    make(map[string]*scheduledCronJob, len(sysConfig.CronJobs)),
		cron:          newCron(),
		entryNames:    make(map[cron.EntryID]string),
		customConfigs: make(map[uint]*model.SubscriptionConfig),
	}
	executor := *s.jobExecutor
	executor.webhookClient = util.NewWebhookClient(sysConfig.WebhookPrivateTargets...)

	// 添加任务
	for _, job := range sysConfig.CronJobs {
		if strings.TrimSpace(job.Name) == "" || job.Name == "default_sub_update" || strings.HasPrefix(job.Name, "sub_update_") {
			return nil, fmt.Errorf("invalid or reserved cron job name %q", job.Name)
		}
		if _, exists := candidate.globalJobs[job.Name]; exists {
			return nil, fmt.Errorf("duplicate cron job name %q", job.Name)
		}
		job.Webhook = append([]config.WebhookConfig(nil), job.Webhook...)
		state := &scheduledCronJob{spec: job}
		candidate.globalJobs[job.Name] = state
		entryID, err := candidate.cron.AddFunc(job.Schedule, func() {
			state.running.Lock()
			defer state.running.Unlock()
			if state.ctx.Err() != nil {
				return
			}
			result := executor.Execute(state.ctx, state.spec)
			s.jobMutex.Lock()
			s.lastRuns[job.Name] = result
			s.jobMutex.Unlock()
		})

		if err != nil {
			return nil, fmt.Errorf("add cron job %q: %w", job.Name, err)
		}

		// 存储任务ID
		candidate.entryNames[entryID] = job.Name
	}

	// 处理订阅更新任务
	// 1. 获取所有订阅自定义配置
	customConfigs, err := s.subsManager.GetAllSubscriptionConfigs()
	if err != nil {
		return nil, fmt.Errorf("get subscription configs: %w", err)
	}

	for _, cfg := range customConfigs {
		// 验证该配置对应的订阅是否未被删除
		sub, err := s.subsManager.GetSubscriptionByID(cfg.SubscriptionID)
		if errors.Is(err, proxy.ErrSubscriptionNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("get subscription %d: %w", cfg.SubscriptionID, err)
		}
		if sub == nil || sub.Status == model.SubscriptionStatusDeleted {
			continue
		}
		if _, exists := candidate.customConfigs[cfg.SubscriptionID]; exists {
			return nil, fmt.Errorf("duplicate subscription config %d", cfg.SubscriptionID)
		}
		cfgCopy := *cfg
		candidate.customConfigs[cfg.SubscriptionID] = &cfgCopy
	}

	// 2. 注册有个性化配置的任务
	// 注意：这里我们只处理 Init 时的状态。UpdateSubscriptionJob 会处理运行时的变化。
	// 为了复用代码，UpdateSubscriptionJob 需要能够创建任务。
	// 但 Init 这里有 sysConfig 上下文。

	for subID, subCfg := range candidate.customConfigs {
		if subCfg.AutoUpdate && strings.TrimSpace(subCfg.UpdateInterval) == "" {
			return nil, fmt.Errorf("subscription %d update interval is empty", subID)
		}
		if subCfg.AutoUpdate {
			entryID, err := addCustomSubJob(candidate.cron, s.subsManager, subID, subCfg, sysConfig.Proxy)
			if err != nil {
				return nil, fmt.Errorf("add custom subscription job %d: %w", subID, err)
			}
			candidate.entryNames[entryID] = "sub_update_" + strconv.FormatUint(uint64(subID), 10)
		}
	}

	// 3. 处理默认订阅更新任务（针对没有自定义配置的订阅）
	if sysConfig.DefaultSub.AutoUpdate && strings.TrimSpace(sysConfig.DefaultSub.Interval) == "" {
		return nil, errors.New("default subscription update interval is empty")
	}
	if sysConfig.DefaultSub.AutoUpdate {
		entryID, err := candidate.cron.AddFunc(sysConfig.DefaultSub.Interval, func() {
			ctx := context.Background()
			log.Infof("Executing default subscription update job (filtered)")

			// 构造下载选项
			var opts *util.DownloadOptions
			if sysConfig.DefaultSub.UseProxy && sysConfig.Proxy.Enabled && sysConfig.Proxy.URL != "" {
				opts = &util.DownloadOptions{
					ProxyURL: sysConfig.Proxy.URL,
				}
			}

			for afterID := uint(0); ; {
				subscriptions, err := s.subsManager.GetSubscriptionsAfterID(afterID, schedulerBatchSize)
				if err != nil {
					log.Errorf("Failed to get subscriptions for default update: %T", err)
					return
				}
				for _, sub := range subscriptions {
					s.configMutex.RLock()
					_, hasCustom := s.customConfigs[sub.ID]
					s.configMutex.RUnlock()
					if !hasCustom {
						if err := s.subsManager.RefreshSubscriptionAsync(ctx, sub.ID, opts); err != nil {
							log.Errorf("Default subscription update failed for sub %d: %T", sub.ID, err)
						}
					}
				}
				if len(subscriptions) < schedulerBatchSize {
					return
				}
				afterID = subscriptions[len(subscriptions)-1].ID
			}
		})

		if err != nil {
			return nil, fmt.Errorf("add default subscription update job: %w", err)
		}
		candidate.entryNames[entryID] = "default_sub_update"
	}
	return candidate, nil
}

func addCustomSubJob(target *cron.Cron, subsManager proxy.SubscriptionManager, subID uint, subCfg *model.SubscriptionConfig, proxyConfig config.Proxy) (cron.EntryID, error) {
	// 使用闭包捕获
	return target.AddFunc(subCfg.UpdateInterval, func() {
		ctx := context.Background()
		log.Infof("Executing custom subscription update job for sub %d", subID)

		var opts *util.DownloadOptions
		if subCfg.UseProxy && proxyConfig.Enabled && proxyConfig.URL != "" {
			opts = &util.DownloadOptions{
				ProxyURL: proxyConfig.URL,
			}
		}

		if err := subsManager.RefreshSubscriptionAsync(ctx, subID, opts); err != nil {
			log.Errorf("Custom subscription update failed for sub %d: %T", subID, err)
		}
	})
}

// BeginStop 停止接受新的 cron 任务并返回正在执行任务的完成 context。
func (s *Scheduler) BeginStop() context.Context {
	s.reloadMutex.Lock()
	defer s.reloadMutex.Unlock()

	s.jobMutex.Lock()
	defer s.jobMutex.Unlock()
	if !s.isRunning {
		return s.stopContext
	}
	s.isRunning = false
	for _, job := range s.globalJobs {
		job.cancel()
	}
	s.stopContext = s.cron.Stop()
	return s.stopContext
}

// Stop 停止调度器并等待正在执行的任务完成。
func (s *Scheduler) Stop() {
	<-s.BeginStop().Done()
	log.Infof("Scheduler stopped")
}

// GetStatus 获取调度器状态
func (s *Scheduler) GetStatus() map[string]interface{} {
	s.jobMutex.Lock()
	defer s.jobMutex.Unlock()

	status := make(map[string]interface{})
	status["is_running"] = s.isRunning

	// 获取所有任务的状态
	jobs := make(map[string]interface{})
	for name, id := range s.jobIDs {
		entry := s.cron.Entry(id)
		jobStatus := make(map[string]interface{})
		jobStatus["next_run"] = entry.Next.Format(time.RFC3339)
		jobStatus["prev_run"] = entry.Prev.Format(time.RFC3339)
		if result, ok := s.lastRuns[name]; ok {
			jobStatus["last_run"] = result
		}
		jobs[name] = jobStatus
	}

	status["jobs"] = jobs
	return status
}
