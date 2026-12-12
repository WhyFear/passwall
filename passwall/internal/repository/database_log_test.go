package repository

import (
	"bytes"
	"context"
	"errors"
	"log"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestDatabaseLogRedactsParametersAndErrors(t *testing.T) {
	var out bytes.Buffer
	l := newDBLogger(log.New(&out, "", 0))
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: l})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	defer sqlDB.Close()
	type row struct {
		ID       uint
		Password string
	}
	require.NoError(t, db.AutoMigrate(&row{}))
	require.ErrorIs(t, db.Where("password = ?", "lookup-secret").First(&row{}).Error, gorm.ErrRecordNotFound)
	require.NotContains(t, out.String(), "record not found")
	require.NoError(t, db.Debug().Create(&[]row{{Password: "batch-secret"}, {Password: "token-secret"}}).Error)
	require.Contains(t, out.String(), "database_log_test.go:")
	require.Error(t, db.Exec("INSERT INTO missing VALUES (?)", "bad-secret").Error)
	require.NoError(t, db.Debug().Raw("SELECT ?", "scan-secret").Scan(new(string)).Error)
	ctx := context.Background()
	l.Warn(ctx, "warn %v", "warning-secret")
	l.LogMode(logger.Info).Info(ctx, "info %v", "info-secret")
	l.Trace(ctx, time.Now().Add(-time.Second), func() (string, int64) { return "SELECT ?", 1 }, nil)
	l.Trace(ctx, time.Now(), func() (string, int64) { return "INSERT ?", 0 }, &pgconn.PgError{Code: "22021", Message: "detail-secret"})
	l.Error(ctx, "init %v", errors.New("dsn-secret"))
	require.NotContains(t, out.String(), "secret")
	require.Contains(t, out.String(), "INSERT")
	require.Contains(t, out.String(), "22021")
	require.Contains(t, out.String(), "SLOW SQL")
	require.Implements(t, (*gorm.ParamsFilter)(nil), l.LogMode(logger.Info))
}
