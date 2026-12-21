package plugin

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/zeromicro/go-zero/core/logx"
	"github.com/zeromicro/go-zero/core/stores/sqlx"

	"github.com/alex2025-sh/ai-workbench/internal/model"
	"github.com/alex2025-sh/ai-workbench/internal/task"
)

// 后台处理的时间参数。
const (
	callTimeout = 10 * time.Second
	syncLease   = time.Minute      // 抢占一张单据的时间，大于 callTimeout；实例崩溃后由下一次 ticker 接手
	maxBackoff  = 10 * time.Minute // 失败重试 5s 起翻倍，不放弃：结果未知的建单必须查清
)

var zero time.Time

// kick 在动作提交后立即处理一次，不等 ticker。失败也没关系，next_sync_at 还在。
func (s *Service) kick(id uint64) {
	run := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*callTimeout)
		defer cancel()
		// 建单成功后马上再查一次，让申请人尽快看到状态
		for range 2 {
			if err := s.syncOne(ctx, id); err != nil {
				logx.WithContext(ctx).Errorf("plugin: object %d: %v", id, err)
				return
			}
		}
	}
	if s.Inline {
		run()
		return
	}
	s.wg.Add(1)
	go func() { defer s.wg.Done(); run() }()
}

// Wait 等待进行中的后台处理结束（进程退出前调用）。
func (s *Service) Wait() { s.wg.Wait() }

// SyncDue 处理到期的单据：建单或查询结果。由 ticker 调用，重复触发无副作用。
func (s *Service) SyncDue(ctx context.Context, limit int) (int, error) {
	ids, err := s.objects.DueSync(ctx, s.Now(), limit)
	if err != nil {
		return 0, err
	}
	var errs []error
	for _, id := range ids {
		if err := s.syncOne(ctx, id); err != nil {
			errs = append(errs, fmt.Errorf("object %d: %w", id, err))
		}
	}
	return len(ids), errors.Join(errs...)
}

// Notify 处理业务方的状态变化通知：把这张单据的下次处理提前到现在，并立即处理一次。
//
// 通知只是「该查了」的提示，不携带状态：状态永远由 Requester.Sync 读回，所以通知重复、乱序、
// 早于建单返回到达，或者干脆丢失，都不会写错状态；丢失时按原来的 next_sync_at 照常轮询。
// 单据不需要后台处理（已到终态、在审批中）、正在被处理，或一个租期内本来就会处理时，什么也不做。
// objectID 是申请单号，也就是 Dispatch 的幂等键。
func (s *Service) Notify(ctx context.Context, pluginKey, objectID string) error {
	e := s.plugins[pluginKey]
	if e == nil || e.m.Object == nil {
		return fmt.Errorf("%w: plugin %s", ErrNotFound, pluginKey)
	}
	o, err := s.objects.FindOneByPluginKeyObjectTypeObjectId(ctx, pluginKey, e.m.Object.Type, objectID)
	if errors.Is(err, model.ErrNotFound) {
		return fmt.Errorf("%w: %s %s", ErrNotFound, pluginKey, objectID)
	}
	if err != nil {
		return err
	}
	now := s.Now()
	pulled, err := s.objects.PullSync(ctx, o.Id, now, now.Add(syncLease))
	if err != nil || !pulled {
		return err
	}
	s.kick(o.Id)
	return nil
}

// syncOne 抢占一张到期的单据并处理。没到期或被别的实例抢到时什么也不做。
// 调用业务方在事务外进行，写回时再锁行；抢占期间单据不会被人修改（dispatching 之后没有人工动作）。
func (s *Service) syncOne(ctx context.Context, id uint64) error {
	now := s.Now()
	ok, err := s.objects.ClaimSync(ctx, id, now, now.Add(syncLease))
	if err != nil || !ok {
		return err
	}
	o, err := s.objects.FindOne(ctx, id)
	if err != nil {
		return err
	}
	e := s.plugins[o.PluginKey]
	if e == nil || e.Requester == nil {
		return fmt.Errorf("%w: plugin %s", ErrNotFound, o.PluginKey)
	}
	data, err := decodeData(o)
	if err != nil {
		return err
	}
	req := Request{ID: o.ObjectId, OwnerID: o.OwnerId, ExternalID: o.ExternalId, Form: data.Form, Now: now}
	cctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	if o.ExternalId == "" {
		ext, err := e.Requester.Dispatch(cctx, req)
		var refused *Refused
		switch {
		case errors.As(err, &refused):
			return s.refused(ctx, e, o, req, refused.Msg)
		case err != nil:
			return s.retry(ctx, o, "建单结果未知，正在用同一单号重试", err)
		}
		return s.save(ctx, o, func(ctx context.Context, session sqlx.Session, cur *model.PluginObject, _ *[]uint64) error {
			cur.ExternalId, cur.NextSyncAt, cur.LastError, cur.SyncAttempts = ext, nullTime(now), "", 0
			return s.log(ctx, session, cur, fmt.Sprintf("sys:%d:dispatched", cur.Id), sysDispatched, systemActor, int64(cur.FlowTaskId), "", resultDone, "外部单号 "+ext)
		})
	}

	p, err := e.Requester.Sync(cctx, req)
	if err != nil {
		return s.retry(ctx, o, "查询结果失败，稍后重试", err)
	}
	phase, err := e.m.phase(p.Status)
	if err != nil {
		return err
	}
	return s.save(ctx, o, func(ctx context.Context, session sqlx.Session, cur *model.PluginObject, kick *[]uint64) error {
		data.Result = p.Result
		cur.Status, cur.Phase, cur.Data = p.Status, int64(phase), encode(data)
		cur.NextSyncAt, cur.LastError, cur.SyncAttempts = nullTime(p.Next), "", 0
		if phase == PhaseInProgress {
			return nil
		}
		cur.NextSyncAt = nullTime(zero)
		label := e.m.Object.Statuses[p.Status].Label
		if err := s.log(ctx, session, cur, fmt.Sprintf("sys:%d:finished", cur.Id), sysFinished, systemActor, int64(cur.FlowTaskId), "", resultDone, label); err != nil {
			return err
		}
		if err := s.notifyOwner(ctx, session, e, cur, e.m.Object.Name+label, kick); err != nil {
			return err
		}
		return s.originFinish(ctx, session, e, cur, phase, kick)
	})
}

// save 锁行写回。单据在抢占后被改过时放弃本次结果，由下一次 ticker 重新处理。
func (s *Service) save(ctx context.Context, seen *model.PluginObject, fn func(ctx context.Context, session sqlx.Session, cur *model.PluginObject, kick *[]uint64) error) error {
	return s.tx(ctx, func(ctx context.Context, session sqlx.Session, kick *[]uint64) error {
		objects := s.objects.WithSession(session)
		cur, err := objects.FindOneForUpdate(ctx, seen.Id)
		if err != nil {
			return err
		}
		if cur.Version != seen.Version {
			return task.ErrStale
		}
		before := *cur
		cur.Version++
		if err := fn(ctx, session, cur, kick); err != nil {
			return err
		}
		if cur.Status == before.Status && cur.Data == before.Data && cur.ExternalId == before.ExternalId && cur.LastError == before.LastError {
			cur.Version-- // 只推进了下次查询时间，前端不需要刷新
		}
		return objects.Update(ctx, cur)
	})
}

// retry 安排下一次重试。界面只显示 msg，原始错误可能带内部地址，只写日志。
func (s *Service) retry(ctx context.Context, o *model.PluginObject, msg string, cause error) error {
	logx.WithContext(ctx).Errorf("plugin: %s %s: %s: %v", o.PluginKey, o.ObjectId, msg, cause)
	return s.save(ctx, o, func(_ context.Context, _ sqlx.Session, cur *model.PluginObject, _ *[]uint64) error {
		backoff := min(5*time.Second<<min(cur.SyncAttempts, 10), maxBackoff)
		cur.SyncAttempts++
		cur.LastError = clip(msg, 500)
		cur.NextSyncAt = nullTime(s.Now().Add(backoff))
		return nil
	})
}

// refused 处理业务方明确拒绝：没有建单，重新生成审批任务，审批人修改后用同一个单号再试。
func (s *Service) refused(ctx context.Context, e *entry, o *model.PluginObject, req Request, msg string) error {
	phase, err := e.m.phase(StatusDispatchRejected)
	if err != nil {
		return err
	}
	create, err := s.flowTask(ctx, e, req, fmt.Sprintf("%s:%d", o.ObjectId, o.Version))
	if err != nil {
		return err
	}
	return s.save(ctx, o, func(ctx context.Context, session sqlx.Session, cur *model.PluginObject, kick *[]uint64) error {
		t, ids, err := s.Tasks.CreateTx(ctx, session, *create)
		if err != nil {
			return err
		}
		*kick = append(*kick, ids...)
		cur.Status, cur.Phase, cur.FlowTaskId = StatusDispatchRejected, int64(phase), uint64(t.ID)
		cur.LastError, cur.NextSyncAt, cur.SyncAttempts = clip(msg, 500), nullTime(zero), 0
		return s.log(ctx, session, cur, fmt.Sprintf("sys:%d:refused:%d", cur.Id, cur.Version), sysRefused, systemActor, t.ID, "", resultRejected, msg)
	})
}
