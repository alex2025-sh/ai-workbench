package nodetypes

import (
	"encoding/json"
	"fmt"
)

// ExternalProcess is the one generic node type the platform adds to support
// level 4: start a process owned by a business system, wait for its normalized
// state, and continue on succeeded / failed / cancelled. It is registered once
// at platform boot, not by any plugin.
func ExternalProcess() Def {
	return Def{
		Type:  "external_process",
		Title: "外部流程",
		ConfigSchema: json.RawMessage(`{
  "title": "外部流程",
  "description": "启动业务系统里的一个流程并等待它结束。业务状态机在业务系统里，平台只看归一化后的状态。",
  "type": "object",
  "additionalProperties": false,
  "required": ["process"],
  "properties": {
    "process": {"type": "string", "pattern": "^[a-z][a-z0-9_]*(\\.[a-z][a-z0-9_]*)+$"},
    "input": {"type": "object", "additionalProperties": {"type": "string"}},
    "confirm_by": {"type": "string", "description": "表达式，求值为确认人。流程声明必须由人启动时必填：平台先给这个人发表单，人确认后才调用 start。"},
    "timeout": {"type": "string", "pattern": "^[0-9]+(s|m|h|d)$"}
  }
}`),
		Ports: func(json.RawMessage) ([]string, map[string]bool, error) {
			return []string{"succeeded", "failed", "cancelled"}, map[string]bool{"cancelled": true}, nil
		},
		Check: func(n Node, refs Refs) []Problem {
			var c struct {
				Process   string `json:"process"`
				ConfirmBy string `json:"confirm_by"`
			}
			_ = json.Unmarshal(n.Config, &c)
			d, ok := refs.Process(c.Process)
			if !ok {
				return []Problem{{"unknown_process", "workflow.nodes." + n.ID + ".config.process", fmt.Sprintf("process %q is not registered or not published", c.Process)}}
			}
			if d.StartRequiresHuman && c.ConfirmBy == "" {
				return []Problem{{"confirm_required", "workflow.nodes." + n.ID + ".config.confirm_by", fmt.Sprintf("process %q only starts from a person's confirmed submit; set confirm_by", c.Process)}}
			}
			return nil
		},
	}
}
