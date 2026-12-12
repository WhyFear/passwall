package proxy

import (
	"errors"
	"fmt"
	"passwall/internal/model"
	"passwall/internal/repository"

	log "github.com/sirupsen/logrus"
)

func markSubscriptionInvalid(repo repository.SubscriptionRepository, subscription *model.Subscription) error {
	subscription.Status = model.SubscriptionStatusInvalid
	if err := repo.UpdateStatus(subscription); err != nil {
		log.Errorf("更新订阅[ID:%d]状态失败，error type: %T", subscription.ID, err)
		return fmt.Errorf("更新订阅状态失败")
	}
	return nil
}

func finishSubscriptionSync(repo repository.SubscriptionRepository, sub *model.Subscription, content []byte, result *proxySyncResult, syncErr error) error {
	if syncErr != nil {
		if errors.Is(syncErr, errSubscriptionInput) {
			return errors.Join(syncErr, markSubscriptionInvalid(repo, sub))
		}
		return syncErr
	}
	updated := *sub
	updated.Status = model.SubscriptionStatusOK
	var err error
	if result.Rejected > 0 || !model.ValidText(string(content)) {
		log.Warnf("订阅[ID:%d]部分同步，保留上次快照，跳过%d个异常节点", sub.ID, result.Rejected)
		err = repo.UpdateStatus(&updated)
	} else {
		updated.Content = string(content)
		err = repo.UpdateStatusAndContent(&updated)
	}
	if err != nil {
		log.Errorf("更新订阅[ID:%d]状态失败，error type: %T", sub.ID, err)
		return fmt.Errorf("更新订阅状态失败")
	}
	sub.Status, sub.Content = updated.Status, updated.Content
	logProxySyncResult(sub, result)
	return nil
}

func logProxySyncResult(subscription *model.Subscription, result *proxySyncResult) {
	if result == nil {
		return
	}
	log.Infof(
		"订阅[ID:%d]同步结果，解析出%d个代理，去重后%d个，新增%d个，更新%d个，跳过%d个",
		subscription.ID,
		result.Parsed,
		result.Unique,
		result.Created,
		result.Updated,
		result.Skipped,
	)
}
