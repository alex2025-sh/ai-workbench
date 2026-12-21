package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	gr "bywork.internal/plugins/request-gift/giftrequest"

	"bywork.internal/pluginruntime/adapters/giftadapter"
	"bywork.internal/pluginruntime/contract"
	"bywork.internal/pluginruntime/plugins"
	"bywork.internal/pluginruntime/plugins/vipinsight"
	"bywork.internal/pluginruntime/registry"
)

var t0 = time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)

// ---- business-side fakes for the gift service's downstream systems ----

type fakeITSM struct{ n int }

func (f *fakeITSM) CreateTicket(_ context.Context, _ *gr.GiftRequest, _ []string) (gr.ITSMTicket, error) {
	f.n++
	id := fmt.Sprintf("ITSM-%d", f.n)
	return gr.ITSMTicket{ID: id, URL: "https://itsm.example/" + id}, nil
}

type fakeVIPOps struct{}

func (fakeVIPOps) Dispatch(context.Context, *gr.GiftRequest, string) (gr.DispatchResult, error) {
	return gr.DispatchResult{Status: gr.DispatchSuccess, Ref: "OPS-1"}, nil
}
func (fakeVIPOps) GetDispatchResult(context.Context, string, string) (gr.DispatchResult, error) {
	return gr.DispatchResult{Status: gr.DispatchSuccess, Ref: "OPS-1"}, nil
}

func f64(v float64) *float64 { return &v }

func giftSchema() gr.FormSchema {
	return gr.FormSchema{Version: "dev-1", Fields: []gr.FieldDef{
		{Key: "uid", Label: "UID", Type: "string", Required: true, ReadOnly: true},
		{Key: "gift_type", Label: "礼品类型", Type: "enum", Required: true, Options: []string{"BIRTHDAY", "RETENTION", "CUSTOM"}},
		{Key: "gift_item", Label: "礼品", Type: "string", Required: true},
		{Key: "amount_usd", Label: "金额", Type: "number", Required: true, Min: f64(1), Max: f64(5000)},
		{Key: "recipient_name", Label: "收件人", Type: "string", Required: true, MaxLen: 100},
		{Key: "delivery_contact", Label: "收货联系方式", Type: "string", Required: true, Sensitive: true},
		{Key: "reason", Label: "理由", Type: "text", Required: true, MaxLen: 500},
	}}
}

type giftEnv struct {
	svc     *gr.Service
	adapter *giftadapter.Adapter
	itsm    *fakeITSM
}

// newGiftService builds the business side: the request-gift service, unchanged,
// behind its adapter, answering at two endpoints.
func newGiftService(t *testing.T, p *Platform) *giftEnv {
	t.Helper()
	tasks := &gr.MemTasks{Tasks: map[string]gr.Task{
		"T1": {ID: "T1", Type: "vip_birthday", UID: "U1", AssigneeRM: "rm-amy", Signal: "birthday_in_14d", CreatedAt: t0},
		"T2": {ID: "T2", Type: "vip_birthday", UID: "U2", AssigneeRM: "rm-amy", Signal: "birthday_in_14d", CreatedAt: t0},
		"T3": {ID: "T3", Type: "vip_birthday", UID: "U1", AssigneeRM: "rm-amy", CreatedAt: t0},
	}}
	profiles := gr.MemProfiles{
		"U1": {UID: "U1", Name: "Alice Wong", Tier: 5, Source: "Organic"},
		"U2": {UID: "U2", Name: "Bob Li", Tier: 3, Source: "Custom"},
	}
	itsm := &fakeITSM{}
	svc := &gr.Service{
		Cfg: gr.DefaultConfig(), Repo: gr.NewMemRepo(), Tasks: tasks, Schemas: gr.StaticSchema(giftSchema()),
		Eligibility: gr.Eligibility{Profiles: profiles, History: &gr.MemGiftHistory{}, Config: gr.MemThresholds{"BIRTHDAY": 4, "RETENTION": 3, "CUSTOM": 6}},
		ITSM:        itsm, VIPOps: fakeVIPOps{}, Clock: &gr.FixedClock{T: t0}, IDs: &gr.SeqIDs{},
	}
	a, err := giftadapter.New(svc, profiles, p.Tracker)
	if err != nil {
		t.Fatal(err)
	}
	p.Ep.AddAdapter("inproc:request-gift-adapter", a)
	p.Ep.AddInvoker("inproc:request-gift", a)
	return &giftEnv{svc: svc, adapter: a, itsm: itsm}
}

func newPlatform(t *testing.T) *Platform {
	t.Helper()
	p, err := New(t0)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func install(t *testing.T, p *Platform, manifest []byte) (*registry.Version, registry.Diff) {
	t.Helper()
	v, d, err := p.Install(manifest, "dev-lee", "lead-wu")
	if err != nil {
		t.Fatal(err)
	}
	return v, d
}

func startVIPInsight(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(vipinsight.Handler(map[string]vipinsight.Profile{
		"U1": {UID: "U1", Tier: 5, Source: "Organic", Region: "HK"},
		"U2": {UID: "U2", Tier: 3, Source: "Custom", Region: "SG"},
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func vipInsight(url string) []byte {
	return plugins.Manifest("vip-insight", map[string]string{"VIP_INSIGHT_URL": url})
}

func envelope(eventType, id string, data any) contract.EventEnvelope {
	b, _ := json.Marshal(data)
	return contract.EventEnvelope{EventType: eventType, EventID: id, Source: "test", OccurredAt: t0, Data: b}
}

func giftFields(uid string) map[string]any {
	return map[string]any{"uid": uid, "gift_type": "BIRTHDAY", "gift_item": "Wine Set", "amount_usd": 200.0,
		"recipient_name": "Alice Wong", "delivery_contact": "+852 ****", "reason": "Birthday gift"}
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

var amy = contract.Actor{ID: "rm-amy", Kind: "human", Permissions: []string{gr.PermRequestGift}}
