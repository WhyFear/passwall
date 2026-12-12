package unlockchecker

import (
	"context"
	"passwall/internal/model"

	"errors"
	"slices"

	log "github.com/sirupsen/logrus"
	"golang.org/x/sync/errgroup"
)

// UnlockCheckManager 管理解锁检测器
type UnlockCheckManager struct {
	factory UnlockCheckFactory
}

// NewUnlockCheckManager 创建解锁检测管理器
func NewUnlockCheckManager(factory UnlockCheckFactory) *UnlockCheckManager {
	return &UnlockCheckManager{factory: factory}
}

// CheckByAll 调用所有已注册的解锁检测器
func (m *UnlockCheckManager) CheckByAll(ctx context.Context, ipProxy *model.IPProxy) ([]*CheckResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ipProxy == nil {
		return nil, errors.New("missing IP proxy")
	}
	allCheckers := m.factory.GetAllUnlockCheckers(ipProxy.KnownUnlock)
	results := make([]*CheckResult, len(allCheckers))

	var g errgroup.Group
	for i, checker := range allCheckers {
		idx := i
		ch := checker
		g.Go(func() (retErr error) {
			defer func() {
				if err := recover(); err != nil {
					retErr = errors.New("unlock checker panic")
					log.Errorf("batch check proxy ip failed, checker: %T, err: %T", ch, err)
				}
			}()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			result := ch.Check(ctx, ipProxy)
			results[idx] = result
			if result == nil || result.Status == CheckStatusFail {
				return errors.New("unlock check failed")
			}
			return nil
		})
	}

	if err := g.Wait(); err != nil {
		return slices.DeleteFunc(results, func(r *CheckResult) bool { return r == nil }), err
	}
	return results, nil
}
