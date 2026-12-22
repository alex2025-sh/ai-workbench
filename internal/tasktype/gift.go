package tasktype

import (
	"fmt"
	"slices"
)

// 礼物申请（vip_gift）是唯一由代码处理流程的任务类型：RM 提交 → COE 审批 → 建单，见 internal/gift。
// 处理人、字段的显示与卡片仍由任务类型配置，代码依赖的部分由 checkGift 在发布时检查。
const (
	GiftKey     = "vip_gift"
	GiftNodeRM  = "rm"
	GiftNodeCOE = "coe"
)

// GiftFields 是礼物申请的字段，全部必填。
var GiftFields = []string{"uid", "site_id", "distribute_logic", "gift_set", "distribution_date", "remark"}

// IsGift 报告是否为礼物申请。它不由数据源关闭或刷新，也没有「开始处理」。
func IsGift(key string) bool { return key == GiftKey }

func checkGift(t *TaskType, add func(path, format string, args ...any)) {
	if t.Source.Kind != SourceAPI {
		add("source.kind", "礼物申请的内容由 RM 填写，数据源只能是 api")
	}
	for _, name := range GiftFields {
		if f, ok := t.Field(name); !ok || f.PII != "" {
			add("fields", "礼物申请需要字段 %s，且不能脱敏（RM 要填写、COE 要核对）", name)
		}
	}
	if len(t.Nodes) != 2 || t.Nodes[0].ID != GiftNodeRM || t.Nodes[1].ID != GiftNodeCOE {
		add("nodes", "礼物申请的节点固定为 rm、coe")
		return
	}
	for i, allowed := range [][]string{{ActionClose, ActionTransfer}, {ActionTransfer}} {
		p := fmt.Sprintf("nodes.%d", i)
		if t.Nodes[i].Claim() {
			add(p+".assignee.kind", "礼物申请不能用群认领，否则任何人都能领走审批")
		}
		for _, a := range t.Nodes[i].Actions {
			if !slices.Contains(allowed, a) {
				add(p+".actions", "礼物申请的这个节点不能启用 %s", a)
			}
		}
	}
}
