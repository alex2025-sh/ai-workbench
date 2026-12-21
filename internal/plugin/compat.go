package plugin

import (
	"fmt"
	"slices"

	"github.com/alex2025-sh/ai-workbench/internal/tasktype"
)

// 插件随平台一起发布，清单的改动会落到已发布的任务类型和还在进行中的单据上。
// 这里给出两样检查：升级前比较新旧清单（Diff），启动时用当前清单检查已发布的任务类型（CheckPublished）。

// ManifestDiff 是同一插件两个版本清单的差异。
type ManifestDiff struct {
	AddedActions    []string // 新增的动作：节点上没有启用前不会出现，不影响已发布的任务类型
	RemovedActions  []string // 删除的动作：启用了它的节点会失效
	RemovedParams   []string // 删除的参数（动作.参数）：绑定了它的节点会失效
	NewRequired     []string // 新增或变为必填的参数（动作.参数）：没绑定它的节点会失效
	RemovedOutcomes []string // 删除的结果（动作.结果）：节点 on 里配置的走向会失效
	RiskRaised      []string // 从 read 变为 commit 的动作：不再对 AI 开放
	RemovedStatuses []string // 删除的单据状态：停在这些状态的进行中单据无法再同步
}

// Breaking 报告新清单是否可能让已发布的任务类型或进行中的单据失效。
func (d ManifestDiff) Breaking() bool {
	return len(d.RemovedActions)+len(d.RemovedParams)+len(d.NewRequired)+len(d.RemovedOutcomes)+len(d.RemovedStatuses) > 0
}

// Diff 比较同一插件的旧清单与新清单。
func Diff(old, cur *Manifest) ManifestDiff {
	var d ManifestDiff
	for _, a := range cur.Actions {
		if _, ok := old.Action(a.Key); !ok {
			d.AddedActions = append(d.AddedActions, a.Key)
		}
	}
	for _, o := range old.Actions {
		a, ok := cur.Action(o.Key)
		if !ok {
			d.RemovedActions = append(d.RemovedActions, o.Key)
			continue
		}
		if o.Outcome != "" && a.Outcome != o.Outcome {
			d.RemovedOutcomes = append(d.RemovedOutcomes, o.Key+"."+o.Outcome)
		}
		if o.Risk == RiskRead && a.Risk == RiskCommit {
			d.RiskRaised = append(d.RiskRaised, o.Key)
		}
		before := map[string]Param{}
		for _, p := range o.Params {
			before[p.Name] = p
		}
		after := map[string]bool{}
		for _, p := range a.Params {
			after[p.Name] = true
			if q, had := before[p.Name]; p.Required && (!had || !q.Required) {
				d.NewRequired = append(d.NewRequired, o.Key+"."+p.Name)
			}
		}
		for _, p := range o.Params {
			if !after[p.Name] {
				d.RemovedParams = append(d.RemovedParams, o.Key+"."+p.Name)
			}
		}
	}
	if old.Object != nil {
		for k := range old.Object.Statuses {
			if cur.Object == nil || cur.Object.Statuses[k].Phase == "" {
				d.RemovedStatuses = append(d.RemovedStatuses, k)
			}
		}
		slices.Sort(d.RemovedStatuses)
	}
	return d
}

// CheckPublished 用当前登记的清单检查已发布的任务类型。插件升级后，已发布的任务类型不会重新走发布校验，
// 删掉的动作、参数或结果要在这里发现，而不是等到有人点按钮时才报错。启动时执行。
func (s *Service) CheckPublished(types []*tasktype.TaskType) []tasktype.Issue {
	var out []tasktype.Issue
	for _, t := range types {
		for _, is := range s.Issues(t) {
			is.Path = fmt.Sprintf("%s: %s", t.Key, is.Path)
			out = append(out, is)
		}
	}
	return out
}
