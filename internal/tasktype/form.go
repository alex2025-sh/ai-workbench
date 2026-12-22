package tasktype

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// Render 返回交给前端插件的结构：input 里的字段占位换成任务的原始值。
func (l Launch) Render(key string, vals Values) Launch {
	in := make(map[string]any, len(l.Input))
	for k, v := range l.Input {
		if s, ok := v.(string); ok {
			v = Render(s, rawValue(key, vals))
		}
		in[k] = v
	}
	l.Input = in
	return l
}

// rawValue 返回字段的原始值（不格式化、不脱敏），占位不能引用设置了脱敏的字段，见 Check。
func rawValue(key string, vals Values) func(string) (string, bool) {
	return func(name string) (string, bool) {
		if name == KeyPlaceholder {
			return key, true
		}
		v, ok := vals[name]
		if !ok || v == nil {
			return "", false
		}
		return fmt.Sprint(v), true
	}
}

// Prefill 用当前任务的字段值求出新任务各字段的默认值。取原始值而不是显示值：金额、时间、枚举带过去后还要参与校验。
func (c *Create) Prefill(key string, vals Values) Values {
	out := Values{}
	for name, tpl := range c.Fields {
		if s := Render(tpl, rawValue(key, vals)); s != "" {
			out[name] = s
		}
	}
	return out
}

// Merge 把提交的内容合并到已有字段上。只接受任务类型声明的字段和标量值，字符串去掉首尾空白。
func (t *TaskType) Merge(cur Values, raw json.RawMessage) (Values, error) {
	out := Values{}
	for k, v := range cur {
		out[k] = v
	}
	if len(raw) == 0 {
		return out, nil
	}
	in := Values{}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("内容不是合法的 JSON：%w", err)
	}
	for k, v := range in {
		if _, ok := t.Field(k); !ok {
			return nil, fmt.Errorf("没有字段 %s", k)
		}
		switch x := v.(type) {
		case string:
			v = strings.TrimSpace(x)
		case json.Number, bool, nil:
		default:
			return nil, fmt.Errorf("字段 %s 只能是单个值", k)
		}
		out[k] = v
	}
	return out, nil
}

var decimal = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)

// CheckValues 按字段定义检查提交的内容；requireAll 为 false 时只检查已填的（AI 代建的任务可以留空，由处理人补齐）。
func (t *TaskType) CheckValues(vals Values, requireAll bool) error {
	for _, f := range t.Fields {
		label := f.Label
		if label == "" {
			label = f.Name
		}
		s := ""
		if v := vals[f.Name]; v != nil {
			s = fmt.Sprint(v)
		}
		if s == "" {
			if f.Required && requireAll {
				return fmt.Errorf("请填写「%s」", label)
			}
			continue
		}
		ok := true
		switch f.Type {
		case FieldNumber, FieldMoney:
			ok = decimal.MatchString(s)
		case FieldDatetime:
			_, ok = ParseTime(s)
		case FieldEnum:
			ok = false
			for _, o := range f.Options {
				ok = ok || o.Value == s
			}
		}
		if !ok {
			return fmt.Errorf("「%s」的内容不正确：%s", label, s)
		}
	}
	return nil
}
