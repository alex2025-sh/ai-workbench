package plugin

import (
	"context"
	"slices"
	"time"

	"github.com/alex2025-sh/ai-workbench/internal/model"
)

const maxSimilar = 5 // 最多提示几张

// repeatKeys 返回写进单据的重复判断依据；插件没有实现 Repeater 时为空。
func repeatKeys(e *entry, form Form, now time.Time) []string {
	r, ok := e.Requester.(Repeater)
	if !ok {
		return nil
	}
	keys, _ := r.Repeats(form, now)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k.Key)
	}
	return out
}

// similar 列出可能重复的其他申请：依据相同，正在进行或已经执行（含部分成功）。已驳回、已撤回、失败的不算。
// 每次查看时现查，所以两张同时在审批的申请会互相提示。单据已经建单后不再提示。
func (s *Service) similar(ctx context.Context, o *model.PluginObject) ([]Similar, error) {
	e := s.plugins[o.PluginKey]
	if !slices.Contains([]string{StatusPendingReview, StatusRejected, StatusDispatchRejected}, o.Status) {
		return nil, nil
	}
	r, ok := e.Requester.(Repeater)
	if !ok {
		return nil, nil
	}
	data, err := decodeData(o)
	if err != nil {
		return nil, err
	}
	mine, since := r.Repeats(data.Form, s.Now())
	if len(mine) == 0 {
		return nil, nil
	}
	keys := make([]string, 0, len(mine))
	for _, k := range mine {
		keys = append(keys, k.Key)
	}
	rows, err := s.objects.Similar(ctx, o, keys, since, maxSimilar)
	if err != nil {
		return nil, err
	}
	var out []Similar
	for _, x := range rows {
		d, err := decodeData(x)
		if err != nil {
			return nil, err
		}
		v := Similar{ID: x.ObjectId, StatusLabel: e.m.Object.Statuses[x.Status].Label, Owner: x.OwnerId, At: x.CreatedAt}
		for _, k := range mine {
			if slices.Contains(d.RepeatKeys, k.Key) {
				v.Matched = append(v.Matched, k.Label)
			}
		}
		out = append(out, v)
	}
	return out, nil
}
