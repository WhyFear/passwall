package proxy

import (
	"context"
	"errors"
	"testing"

	"passwall/internal/model"
	"passwall/internal/repository"
	"passwall/internal/service/task"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProxyServiceGetProxiesByFiltersBuildsRepositoryQuery(t *testing.T) {
	repo := &capturingProxyRepository{
		result: &repository.PageResult{
			Total: 1,
			Items: []*model.Proxy{{Name: "fast"}},
		},
	}
	service := NewProxyService(repo, nil, task.NewTaskManager())
	filters := &repository.NodeFilter{Types: []model.ProxyType{model.ProxyTypeSS}}

	items, total, err := service.GetProxiesByFilters(filters, "download_speed", "ascend", 2, 25)

	require.NoError(t, err)
	assert.Equal(t, int64(1), total)
	require.Len(t, items, 1)
	assert.Equal(t, "fast", items[0].Name)
	assert.Equal(t, 2, repo.query.Page)
	assert.Equal(t, 25, repo.query.PageSize)
	assert.Equal(t, "pinned desc,download_speed ASC", repo.query.OrderBy)
	assert.Equal(t, filters, repo.query.Filters)
}

func TestProxyServiceGetProxiesByFiltersUsesDefaults(t *testing.T) {
	repo := &capturingProxyRepository{
		result: &repository.PageResult{},
	}
	service := NewProxyService(repo, nil, task.NewTaskManager())

	_, _, err := service.GetProxiesByFilters(nil, "", "", 0, 0)

	require.NoError(t, err)
	assert.Equal(t, 1, repo.query.Page)
	assert.Equal(t, 10000, repo.query.PageSize)
	assert.Equal(t, "pinned desc,download_speed DESC", repo.query.OrderBy)
}

func TestProxyServiceGetProxiesByFiltersRejectsUnknownSortField(t *testing.T) {
	repo := &capturingProxyRepository{
		result: &repository.PageResult{},
	}
	service := NewProxyService(repo, nil, task.NewTaskManager())

	_, _, err := service.GetProxiesByFilters(nil, "name; drop table proxies", "ascend", 1, 10)

	require.NoError(t, err)
	assert.Equal(t, "pinned desc,download_speed DESC", repo.query.OrderBy)
}

func TestProxyServiceBanProxyReturnsConflictWhenProxyWriteTaskIsActive(t *testing.T) {
	taskManager := task.NewTaskManager()
	_, started := taskManager.StartTaskWithSpec(context.Background(), task.TaskSpec{
		Type:  task.TaskTypeSpeedTest,
		Total: 1,
		Accesses: []task.TaskAccess{{
			Resource: task.ResourceProxies,
			Mode:     task.AccessModeWrite,
		}},
	})
	require.True(t, started)
	service := NewProxyService(&capturingProxyRepository{}, nil, taskManager)

	_, err := service.BanProxy(context.Background(), BanProxyReq{})

	require.Error(t, err)
	assert.True(t, errors.Is(err, task.ErrTaskConflict), "expected ErrTaskConflict, got: %v", err)
}

func TestSpeedTestMeetsAllEnabledAutoBanThresholds(t *testing.T) {
	req := BanProxyReq{
		DownloadSpeedThreshold: 1000,
		UploadSpeedThreshold:   500,
		PingThreshold:          100,
	}

	assert.True(t, speedTestMeetsThresholds(&model.SpeedTestHistory{
		DownloadSpeed: 1000,
		UploadSpeed:   500,
		Ping:          100,
	}, req))
	assert.False(t, speedTestMeetsThresholds(&model.SpeedTestHistory{
		DownloadSpeed: 999,
		UploadSpeed:   500,
		Ping:          100,
	}, req))
	assert.False(t, speedTestMeetsThresholds(&model.SpeedTestHistory{
		DownloadSpeed: 1000,
		UploadSpeed:   500,
		Ping:          101,
	}, req))
	assert.False(t, speedTestMeetsThresholds(&model.SpeedTestHistory{}, BanProxyReq{}))
	assert.True(t, successRateAtOrBelowThreshold(1, 2, 50))
	assert.True(t, successRateAtOrBelowThreshold(1, 2, 50.1))
}

type capturingProxyRepository struct {
	repository.ProxyRepository
	query  repository.PageQuery
	result *repository.PageResult
	err    error
}

func (r *capturingProxyRepository) FindPage(query repository.PageQuery) (*repository.PageResult, error) {
	r.query = query
	return r.result, r.err
}

type banNodes struct {
	*fakeTesterProxyRepo
	ids []uint
	err error
}

func (r *banNodes) BatchUpdateProxyStatus(ctx context.Context, ids []uint, status model.ProxyStatus) (int64, error) {
	r.ids = ids
	if r.err != nil {
		return 0, r.err
	}
	return int64(len(ids)), nil
}

func (r *banNodes) UpdateProxyStatus(p *model.Proxy) error {
	r.ids = append(r.ids, p.ID)
	return r.err
}

type banHistory struct {
	repository.SpeedTestHistoryRepository
	err error
}

func (h *banHistory) FindByProxyID(id uint, page repository.PageQuery) (repository.SpeedTestHistoryPageResult, error) {
	if page.Page != 1 || page.PageSize != 5 {
		return repository.SpeedTestHistoryPageResult{}, errors.New("unexpected history window")
	}
	result := repository.SpeedTestHistoryPageResult{}
	for i := 0; i < 5; i++ {
		if id == 3 && i == 4 {
			break
		}
		row := &model.SpeedTestHistory{}
		if id == 2 && i == 0 {
			row.DownloadSpeed = 1
		}
		result.Items = append(result.Items, row)
	}
	return result, h.err
}

func TestBanProxyAppliesInclusiveThresholdToExistingHistory(t *testing.T) {
	for _, tt := range []struct {
		threshold float64
		ids       []uint
	}{
		{0, []uint{1}}, {19.9, []uint{1}}, {20, []uint{1, 2}}, {100, []uint{1, 2}},
	} {
		nodes := &banNodes{fakeTesterProxyRepo: &fakeTesterProxyRepo{proxies: []*model.Proxy{{ID: 1}, {ID: 2}, {ID: 3}}}}
		svc := NewProxyService(nodes, &banHistory{}, task.NewTaskManager())
		count, err := svc.BanProxy(context.Background(), BanProxyReq{SuccessRateThreshold: tt.threshold})
		require.NoError(t, err)
		require.EqualValues(t, len(tt.ids), count)
		require.Equal(t, tt.ids, nodes.ids)
	}
	require.True(t, successRateAtOrBelowThreshold(7, 100, 7))
}

func TestBanProxyErrorsAndManualSelection(t *testing.T) {
	nodes := &banNodes{fakeTesterProxyRepo: &fakeTesterProxyRepo{proxies: []*model.Proxy{{ID: 1}, {ID: 2}}}}
	hist := &banHistory{err: errors.New("read failed")}
	svc := NewProxyService(nodes, hist, task.NewTaskManager())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := svc.BanProxy(ctx, BanProxyReq{})
	require.ErrorIs(t, err, context.Canceled)
	_, err = svc.BanProxy(context.Background(), BanProxyReq{})
	require.ErrorIs(t, err, hist.err)
	require.Empty(t, nodes.ids)
	n, err := svc.BanProxy(context.Background(), BanProxyReq{ID: 2})
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	require.Equal(t, []uint{2}, nodes.ids)
	hist.err = nil
	nodes.err = errors.New("write failed")
	n, err = svc.BanProxy(context.Background(), BanProxyReq{})
	require.ErrorIs(t, err, nodes.err)
	require.Zero(t, n)
}
