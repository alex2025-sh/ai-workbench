// Package vipinsight is the level 3 example's business-side code: a stateless
// HTTP capability. It would run in the VIP data team's own service; the
// platform only knows its URL and its input/output schema.
package vipinsight

import (
	"encoding/json"
	"net/http"
)

type Profile struct {
	UID    string `json:"uid"`
	Tier   int    `json:"tier"`
	Source string `json:"source"`
	Region string `json:"region"`
}

// Handler serves {capability, input, idempotency_key, actor} -> {output} | {error}.
func Handler(data map[string]Profile) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Capability string `json:"capability"`
			Input      struct {
				UID string `json:"uid"`
			} `json:"input"`
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		switch req.Capability {
		case "vip_insight.get_profile":
			p, ok := data[req.Input.UID]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "unknown uid"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"output": p})
		case "vip_insight.get_recent_trades":
			_ = json.NewEncoder(w).Encode(map[string]any{"output": map[string]any{"uid": req.Input.UID, "trades": 3}})
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "unknown capability"})
		}
	})
}
