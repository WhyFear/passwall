package repository

import (
	"bytes"
	"context"
	"log"
	"os"
	"testing"

	"passwall/internal/model"

	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestPostgresBanAllMatches(t *testing.T) {
	dsn := os.Getenv("PASSWALL_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set PASSWALL_TEST_POSTGRES_DSN for isolated PostgreSQL tests")
	}
	var logs bytes.Buffer
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: newDBLogger(log.New(&logs, "", 0))})
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	defer pool.Close()
	// Use a single connection and a temporary schema, never an application table.
	require.NoError(t, db.Connection(func(conn *gorm.DB) error {
		conn = conn.Session(&gorm.Session{NewDB: true})
		require.NoError(t, conn.Exec("SET search_path TO pg_temp").Error)
		require.NoError(t, conn.Exec("CREATE TEMP TABLE proxies (id int PRIMARY KEY, status int, updated_at timestamptz)").Error)
		const total = 74247
		require.NoError(t, conn.Exec("INSERT INTO proxies(id,status) SELECT generate_series(1, ?::int), ?", total, model.ProxyStatusFailed).Error)
		ids := make([]uint, total)
		for i := range ids {
			ids[i] = uint(i + 1)
		}
		repo := NewProxyRepository(conn)
		ctx := context.Background()
		require.NoError(t, conn.Exec("ALTER TABLE proxies ADD CONSTRAINT reject_last CHECK (id <> 74247 OR status <> 4)").Error)
		n, err := repo.BatchUpdateProxyStatus(ctx, ids, model.ProxyStatusBanned)
		require.ErrorContains(t, err, "23514")
		require.Zero(t, n)
		var count int64
		require.NoError(t, conn.Model(&model.Proxy{}).Where("status = ?", model.ProxyStatusBanned).Count(&count).Error)
		require.Zero(t, count)
		require.NoError(t, conn.Exec("ALTER TABLE proxies DROP CONSTRAINT reject_last").Error)
		n, err = repo.BatchUpdateProxyStatus(ctx, append(ids, 1, total+1), model.ProxyStatusBanned)
		require.NoError(t, err)
		require.EqualValues(t, total, n)
		require.NoError(t, conn.Model(&model.Proxy{}).Where("status = ?", model.ProxyStatusBanned).Count(&count).Error)
		require.EqualValues(t, total, count)
		n, err = repo.BatchUpdateProxyStatus(ctx, []uint{1, total}, model.ProxyStatusBanned)
		require.NoError(t, err)
		require.Zero(t, n)
		require.NoError(t, conn.Exec("SELECT pg_sleep(0.21), ?::text", "pg-batch-secret").Error)
		require.Contains(t, logs.String(), "SLOW SQL")
		require.NotContains(t, logs.String(), "pg-batch-secret")
		require.Error(t, conn.Raw("SELECT ?::int", "pg-bad-secret").Scan(new(int)).Error)
		require.Contains(t, logs.String(), "SQLSTATE 22P02")
		require.NotContains(t, logs.String(), "pg-bad-secret")
		return nil
	}))
}
