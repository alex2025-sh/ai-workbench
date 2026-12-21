package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
	"time"

	apischema "github.com/alex2025-sh/ai-workbench/api/schema"

	"bywork.internal/pluginruntime/nodetypes"
	"bywork.internal/pluginruntime/plugins"
	"bywork.internal/pluginruntime/registry"
)

// sha256 of ai-workbench api/schema/task_type.schema.json at commit 5e663b9.
const originalSchemaSHA = "7bcd114811c5e07e28e24706cb279b33884387b3c35b4b1fd75553e001c14092"

func TestOriginalSchemaIsUntouched(t *testing.T) {
	p := newPlatform(t) // registers external_process
	sum := sha256.Sum256(nodetypes.OriginalSchema())
	if got := hex.EncodeToString(sum[:]); got != originalSchemaSHA {
		t.Fatalf("task_type.schema.json changed: %s", got)
	}
	composed, err := p.Nodes.ComposedSchema()
	if err != nil {
		t.Fatal(err)
	}
	if string(composed) == string(nodetypes.OriginalSchema()) {
		t.Fatal("composed schema should differ once a node type is registered")
	}
	sum = sha256.Sum256(nodetypes.OriginalSchema())
	if hex.EncodeToString(sum[:]) != originalSchemaSHA {
		t.Fatal("composing must not modify the original")
	}
}

func taskTypes(t *testing.T, manifest []byte) []json.RawMessage {
	t.Helper()
	m, ps := registry.ParseManifest(manifest)
	if len(ps) > 0 {
		t.Fatal(ps)
	}
	return m.Contributes.TaskTypes
}

// Levels 1 to 3 pass ai-workbench's own validator against the original schema:
// a new plugin and a new task type need no schema change.
func TestLevels1To3PassTheOriginalValidator(t *testing.T) {
	for name, level := range map[string]int{"overdue-reminder": 1, "appeal-recheck": 2, "vip-insight": 3} {
		raw := plugins.Manifest(name, map[string]string{"VIP_INSIGHT_URL": "http://vip-insight.internal/mcp"})
		m, _ := registry.ParseManifest(raw)
		if m.Level() != level {
			t.Errorf("%s: level %d, want %d", name, m.Level(), level)
		}
		for _, tt := range taskTypes(t, raw) {
			vs, err := apischema.ValidateTaskType(tt)
			if err != nil || len(vs) > 0 {
				t.Errorf("%s: original validator: %v %v", name, err, vs)
			}
		}
	}
}

// Level 4 uses the generic external_process node. The original schema does
// not know it; the platform registers it once and composes the schema.
func TestLevel4NeedsTheOneTimeGenericNode(t *testing.T) {
	raw := plugins.Manifest("request-gift", nil)
	m, _ := registry.ParseManifest(raw)
	if m.Level() != 4 {
		t.Fatalf("level %d", m.Level())
	}
	tt := taskTypes(t, raw)[0]
	if vs, _ := apischema.ValidateTaskType(tt); len(vs) == 0 {
		t.Fatal("original schema should reject external_process")
	}
	bare := nodetypes.NewRegistry()
	if ps := bare.Validate(tt, nil); len(ps) == 0 || ps[0].Code != "unknown_node_type" {
		t.Fatalf("without registration: %v", ps)
	}
	withNode := nodetypes.NewRegistry()
	if err := withNode.Register(nodetypes.ExternalProcess()); err != nil {
		t.Fatal(err)
	}
	if ps := withNode.Validate(tt, nil); len(ps) > 0 {
		t.Fatalf("composed schema: %v", ps)
	}
}

func TestLevel1ConfigOnly(t *testing.T) {
	p := newPlatform(t)
	install(t, p, plugins.Manifest("overdue-reminder", nil))
	ctx := context.Background()
	runs, err := p.Engine.Ingest(ctx, envelope("ticket.created", "evt-1", map[string]any{"ticket_id": "TK9", "owner": "cs-joe"}))
	if err != nil || len(runs) != 1 {
		t.Fatalf("ingest: %v %d", err, len(runs))
	}
	again, _ := p.Engine.Ingest(ctx, envelope("ticket.created", "evt-1", map[string]any{"ticket_id": "TK9", "owner": "cs-joe"}))
	if len(again) != 0 {
		t.Fatal("the same envelope must not start a second run")
	}
	r := runs[0]
	if r.Status != "running" || r.Waiting["wait_48h"] != "timer" || r.TaskID != "T-TK9" {
		t.Fatalf("run %+v", r)
	}
	p.Clock.Advance(47 * time.Hour)
	p.Engine.Tick(ctx)
	if r.Status != "running" {
		t.Fatal("timer fired early")
	}
	p.Clock.Advance(time.Hour)
	p.Engine.Tick(ctx)
	if r.Status != "completed" || r.Resolution != "reminded" || len(p.Engine.Notifications) != 2 {
		t.Fatalf("run %s %s notifications=%d", r.Status, r.Resolution, len(p.Engine.Notifications))
	}
}

func TestLevel2ExistingCapability(t *testing.T) {
	p := newPlatform(t)
	p.AppealStatus["AP1"] = "COMMITED"
	p.AppealStatus["AP2"] = "PASS"
	install(t, p, plugins.Manifest("appeal-recheck", nil))
	ctx := context.Background()
	r1, _ := p.Engine.Ingest(ctx, envelope("appeal.committed", "e1", map[string]any{"appeal_id": "AP1"}))
	r2, _ := p.Engine.Ingest(ctx, envelope("appeal.committed", "e2", map[string]any{"appeal_id": "AP2"}))
	if r1[0].Resolution != "reminded" || r2[0].Resolution != "already_reviewed" {
		t.Fatalf("%s %s", r1[0].Resolution, r2[0].Resolution)
	}
}

func TestLevel3NewStatelessCapability(t *testing.T) {
	p := newPlatform(t)
	install(t, p, vipInsight(startVIPInsight(t)))
	ctx := context.Background()
	hi, err := p.Engine.Ingest(ctx, envelope("vip.tier_changed", "e1", map[string]any{"uid": "U1"}))
	if err != nil {
		t.Fatal(err)
	}
	lo, _ := p.Engine.Ingest(ctx, envelope("vip.tier_changed", "e2", map[string]any{"uid": "U2"}))
	if hi[0].Resolution != "rm_notified" || lo[0].Resolution != "below_threshold" {
		t.Fatalf("%s %s trail=%v", hi[0].Resolution, lo[0].Resolution, hi[0].Trail)
	}
	last := p.Router.Log[len(p.Router.Log)-1]
	if !last.Allowed || last.Caller != "workflow" || last.Capability != "vip_insight.get_profile" {
		t.Fatalf("router log %+v", last)
	}
}
