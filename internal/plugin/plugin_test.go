package plugin

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/alex2025-sh/ai-workbench/internal/task"
	"github.com/alex2025-sh/ai-workbench/internal/tasktype"
)

const demo = `{"key":"demo","version":"1","name":"示例","views":{"v":{"title":"v"}},"actions":[
 {"key":"demo.open","label":"打开","risk":"read","expose":["task"],"handler":"ui:open","view":"v","outcome":"opened",
  "params":[{"name":"uid","label":"UID","required":true},{"name":"memo","label":"备注"}]}]}`

func TestParseManifest(t *testing.T) {
	if _, err := ParseManifest([]byte(demo)); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string][2]string{
		"unknown field":    {`"version"`, `"ver":"1","version"`},
		"foreign key":      {`demo.open`, `other.open`},
		"unknown handler":  {`ui:open`, `ui:launch`},
		"undefined view":   {`"view":"v"`, `"view":"w"`},
		"missing object":   {`ui:open`, `request:submit`},
		"unsupported risk": {`"risk":"read"`, `"risk":"maybe"`},
	} {
		if _, err := ParseManifest([]byte(strings.Replace(demo, edit[0], edit[1], 1))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestIssues(t *testing.T) {
	s, err := New(nil, nil, nil, nil, nil, Plugin{Manifest: []byte(demo)})
	if err != nil {
		t.Fatal(err)
	}
	check := func(np tasktype.NodePlugin) []string {
		var out []string
		for _, i := range s.Issues(&tasktype.TaskType{Nodes: []tasktype.Node{{ID: "a", Plugins: []tasktype.NodePlugin{np}}}}) {
			out = append(out, i.Path)
		}
		return out
	}
	uid := map[string]tasktype.Binding{"uid": {From: tasktype.BindField, Value: "uid"}}
	for _, c := range []struct {
		np   tasktype.NodePlugin
		want string
	}{
		{tasktype.NodePlugin{Plugin: "demo", Actions: []string{"demo.open"}, Bind: uid, On: map[string]string{"opened": "stay"}}, ""},
		{tasktype.NodePlugin{Plugin: "nope", Actions: []string{"nope.x"}}, "nodes.0.plugins.0.plugin"},
		{tasktype.NodePlugin{Plugin: "demo", Actions: []string{"demo.x"}}, "nodes.0.plugins.0.actions.0"},
		{tasktype.NodePlugin{Plugin: "demo", Actions: []string{"demo.open"}}, "nodes.0.plugins.0.bind.uid"},
		{tasktype.NodePlugin{Plugin: "demo", Actions: []string{"demo.open"}, Bind: uid, On: map[string]string{"closed": "stay"}}, "nodes.0.plugins.0.on.closed"},
	} {
		if got := strings.Join(check(c.np), ","); got != c.want {
			t.Errorf("%+v: got %q want %q", c.np, got, c.want)
		}
	}
}

func TestBindAndMerge(t *testing.T) {
	m, _ := ParseManifest([]byte(demo))
	a, _ := m.Action("demo.open")
	tk := &task.Task{BizKey: "K1", Fields: json.RawMessage(`{"uid":9007199254740993,"n":"5"}`)}
	np := tasktype.NodePlugin{Bind: map[string]tasktype.Binding{"uid": {From: "field", Value: "uid"}, "memo": {From: "template", Value: "{n} {key} {missing}", Editable: true}}}
	b := bind(a, np, tk, "me")
	if len(b) != 2 || b[0].Value != "9007199254740993" || b[1].Value != "5 K1 " {
		t.Fatalf("bound = %+v", b)
	}
	f, locked := merge(Form{"uid": "1", "memo": "mine"}, b)
	if f["uid"] != "9007199254740993" || f["memo"] != "mine" || len(locked) != 1 {
		t.Fatalf("merged = %v locked = %v", f, locked)
	}
}
