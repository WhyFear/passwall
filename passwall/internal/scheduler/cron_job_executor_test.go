package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"testing"
	"time"

	"passwall/config"
	"passwall/internal/model"
	"passwall/internal/service"
	"passwall/internal/service/proxy"
	"passwall/internal/service/task"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCronJobExecutorRunsConfiguredSteps(t *testing.T) {
	taskManager := task.NewTaskManager()
	proxyTester := &fakeCronProxyTester{}
	proxyService := &fakeCronProxyService{proxyIDs: []uint{7, 9}}
	ipDetector := &fakeCronIPDetector{}
	executor := newCronJobExecutor(taskManager, proxyTester, proxyService, ipDetector)

	executor.Execute(context.Background(), config.CronJob{
		Name: "all",
		TestProxy: config.TestProxyConfig{
			Enable: true,
			Status: "1,2",
		},
		AutoBan: config.BanProxyConfig{
			Enable: true,
		},
		IPCheck: config.IPCheckConfig{
			Enable:     true,
			Concurrent: 3,
			IPInfo:     config.IPInfoConfig{Enable: true},
			AppUnlock:  config.AppUnlockConfig{Enable: true},
			Refresh:    true,
		},
	})

	require.NotNil(t, proxyTester.request)
	require.NotNil(t, proxyTester.request.Filters)
	assert.Equal(t, []model.ProxyStatus{model.ProxyStatusOK, model.ProxyStatusFailed}, proxyTester.request.Filters.Status)
	assert.Equal(t, 5, proxyTester.request.Concurrent)
	assert.Equal(t, 5, proxyService.banReq.TestTimes)
	require.NotNil(t, ipDetector.req)
	assert.Equal(t, []uint{7, 9}, ipDetector.req.ProxyIDList)
	assert.True(t, ipDetector.req.IPInfoEnable)
	assert.True(t, ipDetector.req.APPUnlockEnable)
	assert.True(t, ipDetector.req.Refresh)
	assert.True(t, proxyService.since.IsZero())
	assert.Equal(t, 3, ipDetector.req.Concurrent)
}

func TestCronJobExecutorDoesNotUseGlobalTaskSkip(t *testing.T) {
	taskManager := task.NewTaskManager()
	_, started := taskManager.StartTask(context.Background(), task.TaskTypeSpeedTest, 1)
	require.True(t, started)
	proxyTester := &fakeCronProxyTester{}
	executor := newCronJobExecutor(taskManager, proxyTester, &fakeCronProxyService{}, &fakeCronIPDetector{})

	executor.Execute(context.Background(), config.CronJob{
		Name:      "skip",
		TestProxy: config.TestProxyConfig{Enable: true},
	})

	require.NotNil(t, proxyTester.request)
}

func TestCronJobPanicDoesNotFinishUnrelatedTask(t *testing.T) {
	taskManager := task.NewTaskManager()
	run, started := task.StartRun(context.Background(), taskManager, task.TaskTypeSpeedTest, 1)
	require.True(t, started)
	proxyTester := &fakeCronProxyTester{panicOnTest: true}
	executor := newCronJobExecutor(taskManager, proxyTester, &fakeCronProxyService{}, &fakeCronIPDetector{})

	executor.Execute(context.Background(), config.CronJob{
		Name:      "panic",
		TestProxy: config.TestProxyConfig{Enable: true},
	})

	assert.True(t, taskManager.IsRunning(task.TaskTypeSpeedTest))
	run.Finish("")
}

func TestCronJobIPConflictStopsBeforeCompletionWebhook(t *testing.T) {
	executor := newCronJobExecutor(
		task.NewTaskManager(),
		&fakeCronProxyTester{},
		&fakeCronProxyService{proxyIDs: []uint{7}},
		&fakeCronIPDetector{err: task.ErrTaskConflict},
	)

	result := executor.Execute(context.Background(), config.CronJob{
		Name:    "conflict",
		IPCheck: config.IPCheckConfig{Enable: true},
	})

	assert.Equal(t, "conflict", result.Status)
}

func TestCronIPCheckUsesKeysetBatches(t *testing.T) {
	proxyIDs := make([]uint, schedulerBatchSize+1)
	for index := range proxyIDs {
		proxyIDs[index] = uint(index + 1)
	}
	proxyService := &fakeCronProxyService{proxyIDs: proxyIDs}
	ipDetector := &fakeCronIPDetector{}
	executor := newCronJobExecutor(task.NewTaskManager(), &fakeCronProxyTester{}, proxyService, ipDetector)

	result := executor.Execute(context.Background(), config.CronJob{
		Name:    "batch",
		IPCheck: config.IPCheckConfig{Enable: true, Concurrent: 3},
	})

	assert.Equal(t, "success", result.Status)
	assert.Equal(t, []proxyCursorCall{{0, schedulerBatchSize}, {schedulerBatchSize, schedulerBatchSize}}, proxyService.cursorCalls)
	require.Len(t, ipDetector.reqs, 2)
	require.WithinDuration(t, time.Now().Add(-24*time.Hour), proxyService.since, time.Minute)
	assert.Len(t, ipDetector.reqs[0].ProxyIDList, schedulerBatchSize)
	assert.Equal(t, []uint{schedulerBatchSize + 1}, ipDetector.reqs[1].ProxyIDList)
}

func TestBuildProxyFilterIgnoresInvalidStatuses(t *testing.T) {
	filter := buildProxyFilter("bad,1,2")

	require.NotNil(t, filter)
	assert.Equal(t, []model.ProxyStatus{model.ProxyStatusOK, model.ProxyStatusFailed}, filter.Status)
	assert.Nil(t, buildProxyFilter("bad"))
}

type fakeCronProxyTester struct {
	run         func() error
	calls       int
	request     *proxy.TestRequest
	panicOnTest bool
}

func (f *fakeCronProxyTester) TestProxy(ctx context.Context, proxy *model.Proxy) (*model.SpeedTestResult, error) {
	return nil, nil
}

func (f *fakeCronProxyTester) TestProxies(ctx context.Context, request *proxy.TestRequest, async bool) error {
	if f.panicOnTest {
		panic("test panic")
	}
	f.request = request
	f.calls++
	if f.run != nil {
		return f.run()
	}
	return nil
}

type fakeCronProxyService struct {
	ban   func() (int64, error)
	since time.Time
	proxy.ProxyService
	proxyIDs    []uint
	cursorCalls []proxyCursorCall
	banReq      proxy.BanProxyReq
}

type proxyCursorCall struct {
	afterID uint
	limit   int
}

func (f *fakeCronProxyService) BanProxy(ctx context.Context, req proxy.BanProxyReq) (int64, error) {
	f.banReq = req
	if f.ban != nil {
		return f.ban()
	}
	return 0, nil
}

func (f *fakeCronProxyService) GetProxyIDsAfter(afterID uint, limit int, testedSince time.Time) ([]uint, error) {
	f.since = testedSince
	f.cursorCalls = append(f.cursorCalls, proxyCursorCall{afterID, limit})
	result := make([]uint, 0, limit)
	for _, id := range f.proxyIDs {
		if id > afterID {
			result = append(result, id)
			if len(result) == limit {
				break
			}
		}
	}
	return result, nil
}

type fakeCronIPDetector struct {
	run func(*service.BatchIPDetectorReq) (int, error)
	service.IPDetectorService
	req  *service.BatchIPDetectorReq
	reqs []*service.BatchIPDetectorReq
	err  error
}

func (f *fakeCronIPDetector) DetectScheduled(ctx context.Context, req *service.BatchIPDetectorReq) (int, error) {
	f.req = req
	f.reqs = append(f.reqs, req)
	if f.run != nil {
		return f.run(req)
	}
	return len(req.ProxyIDList), f.err
}

type cronTransport func(*http.Request) (*http.Response, error)

func (f cronTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func notificationJob() config.CronJob {
	return config.CronJob{Name: "morning", Schedule: "0 0 0 1 1 *", TestProxy: config.TestProxyConfig{Enable: true},
		AutoBan: config.BanProxyConfig{Enable: true}, Webhook: []config.WebhookConfig{
			{Method: "PUT", URL: "https://93.184.216.34/a?token=secret"},
			{Method: "PUT", URL: "https://93.184.216.34/b", Header: "X-Auth: secret"},
		}}
}

func TestOverlapWaitsForIPReleaseAndNotifiesOnce(t *testing.T) {
	tm := task.NewTaskManager()
	held, ok := task.StartRunWithSpec(context.Background(), tm, task.GlobalSpec(task.TaskTypeCheckIp, 1))
	require.True(t, ok)
	defer held.Finish("")
	conflict := make(chan struct{}, 2)
	speed := &fakeCronProxyTester{run: func() error {
		run, ok := task.StartRunWithSpec(context.Background(), tm, task.GlobalSpec(task.TaskTypeSpeedTest, 1))
		if !ok {
			conflict <- struct{}{}
			return task.ErrTaskConflict
		}
		run.Finish("")
		return nil
	}}
	bans := 0
	nodes := &fakeCronProxyService{ban: func() (int64, error) { bans++; return 74247, nil }}
	exec := newCronJobExecutor(tm, speed, nodes, nil)
	var calls []string
	exec.webhookClient.Client.Transport = cronTransport(func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		return &http.Response{StatusCode: 204, Body: http.NoBody, Request: r}, nil
	})
	done := make(chan jobResult, 1)
	go func() { done <- exec.Execute(context.Background(), notificationJob()) }()
	select {
	case <-conflict:
	case <-time.After(time.Second):
		t.Fatal("missing initial conflict")
	}
	held.Finish("")
	select {
	case result := <-done:
		require.True(t, result.Retried)
		require.Equal(t, "success", result.Status)
		require.Equal(t, 2, speed.calls)
		require.Equal(t, 1, bans)
		require.EqualValues(t, 74247, result.Banned)
		require.Equal(t, []string{"PUT /a", "PUT /b"}, calls)
		require.Len(t, result.Webhooks, 2)
		require.Equal(t, 204, result.Webhooks[1].Status)
		body, err := json.Marshal(result)
		require.NoError(t, err)
		require.Contains(t, string(body), `"target":1`)
		require.Contains(t, string(body), `"target":2`)
		require.NotContains(t, string(body), "secret")
	case <-time.After(time.Second):
		t.Fatal("release did not resume speed test")
	}
}

func TestCronSuppressesNotificationsAfterAbnormalStep(t *testing.T) {
	for _, tt := range []struct {
		name           string
		speed, ban, ip error
		want           string
	}{
		{"cancellation", context.Canceled, nil, nil, "canceled"},
		{"speed write", &task.BatchError{Failed: 1, Total: 2}, nil, nil, "partial"},
		{"speed conflict", task.ErrTaskAlreadyRunning, nil, nil, "conflict"},
		{"ban write", nil, errors.New("db-secret"), nil, "failed"},
		{"ban conflict", nil, task.ErrTaskConflict, nil, "conflict"},
		{"IP conflict", nil, nil, task.ErrTaskConflict, "conflict"},
		{"IP partial", nil, nil, &task.BatchError{Failed: 1, Total: 2}, "partial"},
		{"IP failed", nil, nil, &task.BatchError{Failed: 2, Total: 2}, "failed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			speed := &fakeCronProxyTester{run: func() error { return tt.speed }}
			nodes := &fakeCronProxyService{proxyIDs: []uint{1, 2}, ban: func() (int64, error) { return 0, tt.ban }}
			exec := newCronJobExecutor(task.NewTaskManager(), speed, nodes, &fakeCronIPDetector{err: tt.ip})
			calls := 0
			exec.webhookClient.Client.Transport = cronTransport(func(*http.Request) (*http.Response, error) { calls++; return nil, errors.New("unexpected") })
			job := notificationJob()
			job.IPCheck.Enable = true
			result := exec.Execute(context.Background(), job)
			require.Equal(t, tt.want, result.Status)
			require.Empty(t, result.Webhooks)
			require.Zero(t, calls)
			if tt.speed == task.ErrTaskAlreadyRunning {
				require.Equal(t, 2, speed.calls)
			} else {
				require.Equal(t, 1, speed.calls)
			}
		})
	}
}

func TestCronResumesOnlyBlockedIPBatch(t *testing.T) {
	ids := make([]uint, schedulerBatchSize+1)
	for i := range ids {
		ids[i] = uint(i + 1)
	}
	ip := &fakeCronIPDetector{}
	ip.run = func(req *service.BatchIPDetectorReq) (int, error) {
		switch len(ip.reqs) {
		case 1:
			return 0, nil // all complete or cooling
		case 2:
			return 0, task.ErrTaskConflict
		default:
			return 1, &task.BatchError{Total: 1, Failed: 1}
		}
	}
	speed := &fakeCronProxyTester{}
	exec := newCronJobExecutor(task.NewTaskManager(), speed, &fakeCronProxyService{proxyIDs: ids}, ip)
	job := notificationJob()
	job.IPCheck.Enable = true
	job.Webhook = nil
	result := exec.Execute(context.Background(), job)
	require.Equal(t, "failed", result.Status)
	require.True(t, result.Retried)
	require.Equal(t, 1, speed.calls)
	require.Len(t, ip.reqs, 3)
	require.Equal(t, []uint{schedulerBatchSize + 1}, ip.reqs[1].ProxyIDList)
	require.Equal(t, ip.reqs[1], ip.reqs[2])
}

func TestCronConflictingStepWaitIsBounded(t *testing.T) {
	tm := task.NewTaskManager()
	held, ok := task.StartRunWithSpec(context.Background(), tm, task.GlobalSpec(task.TaskTypeCheckIp, 1))
	require.True(t, ok)
	defer held.Finish("")
	speed := &fakeCronProxyTester{run: func() error { return task.ErrTaskConflict }}
	exec := newCronJobExecutor(tm, speed, nil, nil)
	exec.retryTimeout = time.Millisecond
	result := exec.Execute(context.Background(), notificationJob())
	require.Equal(t, "conflict", result.Status)
	require.False(t, result.Retried)
	require.Equal(t, 1, speed.calls)
}

func TestSchedulerStopCancelsWaitAndStoresSafeStatus(t *testing.T) {
	tm := task.NewTaskManager()
	held, ok := task.StartRunWithSpec(context.Background(), tm, task.GlobalSpec(task.TaskTypeCheckIp, 1))
	require.True(t, ok)
	defer held.Finish("")
	started := make(chan struct{}, 2)
	speed := &fakeCronProxyTester{run: func() error { started <- struct{}{}; return task.ErrTaskConflict }}
	s := NewScheduler()
	s.SetServices(tm, speed, &fakeSubscriptionManager{}, nil, nil)
	require.NoError(t, s.Init(config.Config{CronJobs: []config.CronJob{notificationJob()}}))
	defer s.Stop()
	job := s.cron.Entry(s.jobIDs["morning"]).WrappedJob
	done := make(chan struct{})
	go func() { job.Run(); close(done) }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("speed test did not start")
	}
	job.Run()
	s.BeginStop()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("pending retry was not canceled")
	}
	require.Equal(t, 1, speed.calls)
	raw, err := json.Marshal(s.GetStatus())
	require.NoError(t, err)
	require.Contains(t, string(raw), "last_run")
	require.Contains(t, string(raw), "canceled")
	require.NotContains(t, string(raw), "secret")
}

func TestSkippedLocalProbeKeepsBanWindowButSuppressesWebhook(t *testing.T) {
	speed := &fakeCronProxyTester{run: func() error { return &task.BatchError{Skipped: 1, Total: 2} }}
	nodes := &fakeCronProxyService{ban: func() (int64, error) { return 2, nil }}
	exec := newCronJobExecutor(task.NewTaskManager(), speed, nodes, nil)
	exec.webhookClient.Client.Transport = cronTransport(func(*http.Request) (*http.Response, error) { t.Fatal("unexpected webhook"); return nil, nil })
	result := exec.Execute(context.Background(), notificationJob())
	require.Equal(t, "partial", result.Status)
	require.Equal(t, "success", result.Steps[task.TaskTypeBanProxy])
	require.EqualValues(t, 2, result.Banned)
	require.Empty(t, result.Webhooks)
}

type blockingCronTester struct {
	proxy.Tester
	started chan context.Context
	release chan struct{}
}

func (t *blockingCronTester) TestProxies(ctx context.Context, _ *proxy.TestRequest, _ bool) error {
	t.started <- ctx
	select {
	case <-t.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestReloadKeepsUnchangedJobRunningAndRetainsLastResult(t *testing.T) {
	speed := &blockingCronTester{started: make(chan context.Context, 2), release: make(chan struct{})}
	s := NewScheduler()
	s.SetServices(task.NewTaskManager(), speed, &fakeSubscriptionManager{}, &fakeCronProxyService{}, nil)
	cfg := config.Config{CronJobs: []config.CronJob{
		{Name: "speed", Schedule: "0 0 0 1 1 *", TestProxy: config.TestProxyConfig{Enable: true}, AutoBan: config.BanProxyConfig{Enable: true}},
		{Name: "other", Schedule: "0 0 1 1 1 *"},
	}}
	require.NoError(t, s.Init(cfg))
	defer s.Stop()
	id := s.jobIDs["speed"]
	other := s.jobIDs["other"]
	done := make(chan struct{})
	entry := s.cron.Entry(id)
	go func() { entry.WrappedJob.Run(); close(done) }()
	ctx := <-speed.started

	cfg.Concurrent++
	cfg.CronJobs[0].Webhook = []config.WebhookConfig{} // Web 表单回写空列表
	cfg.CronJobs[1].Schedule = "0 0 2 1 1 *"
	require.NoError(t, s.Init(cfg))
	require.NoError(t, ctx.Err())
	require.Equal(t, id, s.jobIDs["speed"])
	require.NotEqual(t, other, s.jobIDs["other"])
	s.cron.Entry(id).WrappedJob.Run()
	require.Empty(t, speed.started)
	close(speed.release)
	<-done

	cfg.CronJobs = cfg.CronJobs[:1]
	require.NoError(t, s.Init(cfg))
	jobs := s.GetStatus()["jobs"].(map[string]any)
	require.NotContains(t, jobs, "other")
	result := jobs["speed"].(map[string]any)["last_run"].(jobResult)
	require.Equal(t, "success", result.Steps[task.TaskTypeBanProxy])
}

func TestReloadCancelsReplacedOrRemovedJob(t *testing.T) {
	for _, change := range []string{"schedule", "remove", "webhook", "private target"} {
		t.Run(change, func(t *testing.T) {
			speed := &blockingCronTester{started: make(chan context.Context, 1), release: make(chan struct{})}
			s := NewScheduler()
			s.SetServices(task.NewTaskManager(), speed, &fakeSubscriptionManager{}, nil, nil)
			cfg := config.Config{CronJobs: []config.CronJob{notificationJob()},
				WebhookPrivateTargets: []config.WebhookPrivateTarget{{IPs: []netip.Addr{netip.MustParseAddr("192.168.1.1")}}}}
			require.NoError(t, s.Init(cfg))
			defer s.Stop()
			id := s.jobIDs["morning"]
			go s.cron.Entry(id).WrappedJob.Run()
			ctx := <-speed.started
			switch change {
			case "schedule":
				cfg.CronJobs[0].Schedule = "0 0 1 1 1 *"
			case "remove":
				cfg.CronJobs = nil
			case "webhook":
				cfg.CronJobs[0].Webhook[0].Method = "POST"
			case "private target":
				cfg.WebhookPrivateTargets[0].IPs[0] = netip.MustParseAddr("192.168.1.2")
			}
			require.NoError(t, s.Validate(cfg))
			require.NoError(t, ctx.Err())
			require.NoError(t, s.Init(cfg))
			require.ErrorIs(t, ctx.Err(), context.Canceled)
			require.NotEqual(t, id, s.jobIDs["morning"])
			require.NotContains(t, s.lastRuns, "morning")
		})
	}
}

func TestReloadOnlyReplacesSubscriptionsUsingChangedProxy(t *testing.T) {
	const interval = "0 0 0 1 1 *"
	sub := &model.SubscriptionConfig{SubscriptionID: 7, AutoUpdate: true, UpdateInterval: interval, UseProxy: true}
	manager := &fakeSubscriptionManager{sub: &model.Subscription{ID: 7}, configs: []*model.SubscriptionConfig{sub}}
	s := NewScheduler()
	s.SetServices(nil, nil, manager, nil, nil)
	cfg := config.Config{DefaultSub: config.DefaultSubscriptionUpdateConfig{AutoUpdate: true, Interval: interval}}
	require.NoError(t, s.Init(cfg))
	defer s.Stop()
	custom, general := s.jobIDs["sub_update_7"], s.jobIDs["default_sub_update"]
	cfg.Concurrent++
	require.NoError(t, s.Init(cfg))
	require.Equal(t, custom, s.jobIDs["sub_update_7"])
	cfg.Proxy = config.Proxy{Enabled: true, URL: "http://proxy.test"}
	require.NoError(t, s.Init(cfg))
	require.NotEqual(t, custom, s.jobIDs["sub_update_7"])
	require.Equal(t, general, s.jobIDs["default_sub_update"])
	sub.AutoUpdate = false
	require.NoError(t, s.Init(cfg))
	require.NotContains(t, s.jobIDs, "sub_update_7")
}
