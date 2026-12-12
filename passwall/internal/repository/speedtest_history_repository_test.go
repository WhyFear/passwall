package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"passwall/internal/model"

	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestSpeedTestHistoryRepositoryReturnsCountError(t *testing.T) {
	db := newSpeedTestHistoryRepositoryTestDB(t)
	wantErr := errors.New("count failed")
	require.NoError(t, db.Callback().Query().After("gorm:query").Register("fail_count", func(tx *gorm.DB) {
		if _, ok := tx.Statement.Dest.(*int64); ok {
			tx.AddError(wantErr)
		}
	}))

	_, err := NewSpeedTestHistoryRepository(db).FindByProxyID(1, PageQuery{})

	require.ErrorIs(t, err, wantErr)
}

func TestSpeedTestHistoryRepositoryBatchFindLatestSummariesUsesLimitAndOrder(t *testing.T) {
	db := newSpeedTestHistoryRepositoryTestDB(t)
	repo := NewSpeedTestHistoryRepository(db)
	now := time.Now()

	for i := 0; i < 7; i++ {
		require.NoError(t, db.Create(&model.SpeedTestHistory{
			ProxyID:       1,
			DownloadSpeed: i + 1,
			CreatedAt:     now.Add(-time.Duration(i) * time.Minute),
			TestTime:      now.Add(-time.Duration(i) * time.Minute),
		}).Error)
	}
	require.NoError(t, db.Create(&model.SpeedTestHistory{
		ProxyID:       2,
		DownloadSpeed: 99,
		CreatedAt:     now,
		TestTime:      now,
	}).Error)

	result, err := repo.BatchFindLatestSummariesByProxyIDList([]uint{1, 2, 3}, 5)

	require.NoError(t, err)
	require.Len(t, result[1], 5)
	assert.Equal(t, 1, result[1][0].DownloadSpeed)
	assert.Equal(t, 5, result[1][4].DownloadSpeed)
	require.Len(t, result[2], 1)
	assert.Equal(t, 99, result[2][0].DownloadSpeed)
	assert.NotContains(t, result, uint(3))
}

func TestSpeedTestHistoryRepositoryBatchFindLatestSummariesEmptyInput(t *testing.T) {
	db := newSpeedTestHistoryRepositoryTestDB(t)
	repo := NewSpeedTestHistoryRepository(db)

	result, err := repo.BatchFindLatestSummariesByProxyIDList(nil, 5)

	require.NoError(t, err)
	assert.Empty(t, result)
}

func newSpeedTestHistoryRepositoryTestDB(t *testing.T) *gorm.DB {
	t.Helper()

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.SpeedTestHistory{}))
	return db
}

func TestSpeedTestResultCommitsProxyAndHistoryTogether(t *testing.T) {
	for _, tc := range []struct {
		name    string
		trigger string
		status  model.ProxyStatus
	}{
		{"success", "", model.ProxyStatusOK},
		{"banned during probe", "", model.ProxyStatusBanned},
		{"update failed", "BEFORE UPDATE ON proxies BEGIN SELECT RAISE(ABORT, 'failed'); END", model.ProxyStatusOK},
		{"history failed", "BEFORE INSERT ON speed_test_histories BEGIN SELECT RAISE(ABORT, 'failed'); END", model.ProxyStatusOK},
		{"history skipped", "BEFORE INSERT ON speed_test_histories BEGIN SELECT RAISE(IGNORE); END", model.ProxyStatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newSpeedTestHistoryRepositoryTestDB(t)
			require.NoError(t, db.AutoMigrate(&model.Proxy{}))
			require.NoError(t, db.Create(&model.Proxy{ID: 1, Status: tc.status, DownloadSpeed: 100}).Error)
			if tc.trigger != "" {
				require.NoError(t, db.Exec("CREATE TRIGGER fail_write "+tc.trigger).Error)
			}
			history := &model.SpeedTestHistory{ProxyID: 1, TestTime: time.Now()}
			err := NewSpeedTestHistoryRepository(db).SaveSpeedTestResult(context.Background(), history, model.ProxyStatusFailed)
			node, readErr := NewProxyRepository(db).FindByID(1)
			require.NoError(t, readErr)
			var count int64
			require.NoError(t, db.Model(&model.SpeedTestHistory{}).Count(&count).Error)
			if tc.trigger != "" || tc.status == model.ProxyStatusBanned {
				require.Error(t, err)
				require.Equal(t, tc.status, node.Status)
				require.Equal(t, 100, node.DownloadSpeed)
				require.Nil(t, node.LatestTestTime)
				require.Zero(t, count)
				return
			}
			require.NoError(t, err)
			require.Equal(t, model.ProxyStatusFailed, node.Status)
			require.Zero(t, node.DownloadSpeed)
			require.True(t, node.LatestTestTime.Equal(history.TestTime))
			require.EqualValues(t, 1, count)
		})
	}
}
