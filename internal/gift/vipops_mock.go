package gift

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
)

// VipOpsMock 是本地开发与测试用的 VipOps：同一个 Idempotency-Key 只建一个任务。按礼物套组的内容模拟异常：
//   - 含「拒绝」：明确拒绝；
//   - 含「超时」：第一次其实建成了，但返回 504，重试才拿到单号；
//   - 含「故障」：一直返回 503，不建单。
type VipOpsMock struct {
	mu    sync.Mutex
	jobs  map[string]string // 幂等键 → 单号
	calls int
	Down  bool // 整个服务不可用
}

// Stats 返回收到的请求数与建成的任务数。
func (m *VipOpsMock) Stats() (calls, jobs int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls, len(m.jobs)
}

// SetDown 模拟服务不可用与恢复。
func (m *VipOpsMock) SetDown(v bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Down = v
}

func (m *VipOpsMock) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	reply := func(code int, body map[string]string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(body)
	}
	var in job
	key := r.Header.Get("Idempotency-Key")
	if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/api/v1/gift-jobs") || key == "" || json.NewDecoder(r.Body).Decode(&in) != nil {
		reply(http.StatusBadRequest, map[string]string{"message": "bad request"})
		return
	}
	if m.Down || strings.Contains(in.GiftSet, "故障") {
		reply(http.StatusServiceUnavailable, map[string]string{"message": "service unavailable"})
		return
	}
	if strings.Contains(in.GiftSet, "拒绝") {
		reply(http.StatusUnprocessableEntity, map[string]string{"message": "礼物套组「" + in.GiftSet + "」不能用于站点 " + in.SiteID})
		return
	}
	id, seen := m.jobs[key]
	if !seen {
		if m.jobs == nil {
			m.jobs = map[string]string{}
		}
		id = fmt.Sprintf("JOB-%04d", len(m.jobs)+1)
		m.jobs[key] = id
		if strings.Contains(in.GiftSet, "超时") {
			reply(http.StatusGatewayTimeout, map[string]string{"message": "timeout"})
			return
		}
	}
	reply(http.StatusOK, map[string]string{"job_id": id})
}
