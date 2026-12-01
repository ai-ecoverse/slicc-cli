package integration

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

type jobBoot struct {
	id, controller, state string
	events                []map[string]any
}

type jobHub struct {
	t            *testing.T
	srv          *httptest.Server
	mu           sync.Mutex
	trayID       string
	joinTok      string
	ctrlTok      string
	controllerID string
	leaderKey    string
	out          chan []byte
	boots        map[string]*jobBoot
	seq          int
	creates      int
}

func newJobHub(t *testing.T) *jobHub {
	t.Helper()
	h := &jobHub{t: t, boots: map[string]*jobBoot{}}
	h.srv = httptest.NewServer(http.HandlerFunc(h.serve))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *jobHub) serve(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/tray" && r.Method == http.MethodPost:
		h.create(w)
	case strings.HasPrefix(r.URL.Path, "/controller/") && strings.EqualFold(r.Header.Get("Upgrade"), "websocket"):
		h.socket(w, r)
	case strings.HasPrefix(r.URL.Path, "/controller/") && r.Method == http.MethodPost:
		h.claim(w, r)
	case strings.HasPrefix(r.URL.Path, "/join/") && r.Method == http.MethodPost:
		h.join(w, r)
	default:
		writeHubJSON(w, http.StatusNotFound, map[string]any{"error": "Not found", "code": "NOT_FOUND"})
	}
}

func (h *jobHub) create(w http.ResponseWriter) {
	h.mu.Lock()
	h.creates++
	h.trayID = "tray-" + randomToken(4)
	h.joinTok = h.trayID + "." + randomToken(18)
	h.ctrlTok = h.trayID + "." + randomToken(18)
	base := h.srv.URL
	caps := map[string]any{
		"join":       map[string]any{"token": h.joinTok, "url": base + "/join/" + h.joinTok},
		"controller": map[string]any{"token": h.ctrlTok, "url": base + "/controller/" + h.ctrlTok},
		"webhook":    map[string]any{"token": h.trayID + ".hook", "url": base + "/webhook/" + h.trayID + ".hook"},
	}
	body := map[string]any{"trayId": h.trayID, "createdAt": hubNow(), "capabilities": caps}
	h.mu.Unlock()
	writeHubJSON(w, http.StatusCreated, body)
}

func (h *jobHub) claim(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ControllerID string `json:"controllerId"`
		Runtime      string `json:"runtime"`
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil || body.ControllerID == "" || body.Runtime != "slicc-lease-job/1" {
		writeHubJSON(w, http.StatusBadRequest, map[string]any{"error": "bad claim", "code": "INVALID_CLAIM"})
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if strings.TrimPrefix(r.URL.Path, "/controller/") != h.ctrlTok {
		writeHubJSON(w, http.StatusForbidden, map[string]any{"error": "Invalid controller capability", "code": "INVALID_CONTROLLER_CAPABILITY"})
		return
	}
	h.controllerID, h.leaderKey = body.ControllerID, randomToken(16)
	ws := "ws://" + r.Host + "/controller/" + h.ctrlTok + "?controllerId=" + h.controllerID + "&leaderKey=" + h.leaderKey
	writeHubJSON(w, http.StatusOK, map[string]any{"trayId": h.trayID, "controllerId": h.controllerID, "role": "leader", "leaderKey": h.leaderKey, "leader": map[string]any{"controllerId": h.controllerID, "connected": false}, "websocket": map[string]any{"url": ws}})
}

func (h *jobHub) socket(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	h.mu.Lock()
	ok := h.out == nil && h.leaderKey != "" && strings.TrimPrefix(r.URL.Path, "/controller/") == h.ctrlTok && q.Get("controllerId") == h.controllerID && q.Get("leaderKey") == h.leaderKey
	h.mu.Unlock()
	if !ok {
		writeHubJSON(w, http.StatusForbidden, map[string]any{"error": "Only the elected leader may open the tray WebSocket", "code": "LEADER_ONLY"})
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	conn.SetReadLimit(1 << 20)
	out := make(chan []byte, 256)
	h.mu.Lock()
	h.out = out
	h.mu.Unlock()
	ctx, cancel := context.WithCancel(r.Context())
	defer func() {
		cancel()
		_ = conn.CloseNow()
		h.mu.Lock()
		h.out = nil
		h.mu.Unlock()
	}()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case b := <-out:
				if conn.Write(ctx, websocket.MessageText, b) != nil {
					return
				}
			}
		}
	}()
	h.toLeader(map[string]any{"type": "leader.connected", "trayId": h.trayID, "controllerId": h.controllerID})
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		h.fromLeader(data)
	}
}

func (h *jobHub) toLeader(v any) {
	b, _ := json.Marshal(v)
	h.mu.Lock()
	out := h.out
	h.mu.Unlock()
	if out != nil {
		select {
		case out <- b:
		default:
		}
	}
}

func (h *jobHub) fromLeader(data []byte) {
	var m map[string]any
	if json.Unmarshal(data, &m) != nil {
		return
	}
	kind, _ := m["type"].(string)
	id, _ := m["bootstrapId"].(string)
	h.mu.Lock()
	b := h.boots[id]
	switch kind {
	case "ping":
		h.mu.Unlock()
		h.toLeader(map[string]any{"type": "pong", "trayId": h.trayID})
		return
	case "bootstrap.offer":
		if b != nil {
			b.state = "offered"
			b.events = append(b.events, map[string]any{"type": "bootstrap.offer", "offer": m["offer"]})
		}
	case "bootstrap.ice_candidate":
		if b != nil {
			b.events = append(b.events, map[string]any{"type": "bootstrap.ice_candidate", "candidate": m["candidate"]})
		}
	case "bootstrap.failed":
		if b != nil {
			b.state = "failed"
			failure := map[string]any{"code": m["code"], "message": m["message"], "retryable": false, "retryAfterMs": nil, "failedAt": hubNow()}
			b.events = append(b.events, map[string]any{"type": "bootstrap.failed", "failure": failure})
		}
	}
	h.mu.Unlock()
}

func (h *jobHub) summary(controller string) map[string]any {
	return map[string]any{"trayId": h.trayID, "controllerId": controller, "role": "follower", "trust": "full", "leader": map[string]any{"controllerId": h.controllerID, "connected": h.out != nil, "reconnectDeadline": nil}, "participantCount": 2}
}

func (b *jobBoot) status() map[string]any {
	return map[string]any{"controllerId": b.controller, "bootstrapId": b.id, "attempt": 1, "state": b.state, "expiresAt": time.Now().Add(20 * time.Second).UTC().Format(time.RFC3339Nano), "cursor": len(b.events), "maxRetries": 3, "retriesRemaining": 3, "retryAfterMs": nil, "failure": nil}
}

func (h *jobHub) reply(b *jobBoot, controller string, events []map[string]any) map[string]any {
	out := h.summary(controller)
	if b != nil {
		out["bootstrap"] = b.status()
	}
	if events == nil {
		events = []map[string]any{}
	}
	out["events"] = events
	out["iceServers"] = []any{}
	return out
}

func (h *jobHub) join(w http.ResponseWriter, r *http.Request) {
	body := map[string]any{}
	_ = json.NewDecoder(r.Body).Decode(&body)
	controller, _ := body["controllerId"].(string)
	action, _ := body["action"].(string)
	id, _ := body["bootstrapId"].(string)
	h.mu.Lock()
	if strings.TrimPrefix(r.URL.Path, "/join/") != h.joinTok {
		h.mu.Unlock()
		writeHubJSON(w, http.StatusForbidden, map[string]any{"error": "Invalid join capability", "code": "INVALID_JOIN_CAPABILITY"})
		return
	}
	b := h.boots[id]
	if action != "" && (b == nil || b.controller != controller) {
		h.mu.Unlock()
		writeHubJSON(w, http.StatusNotFound, map[string]any{"error": "Bootstrap not found", "code": "BOOTSTRAP_NOT_FOUND"})
		return
	}
	var forward map[string]any
	var out map[string]any
	status := http.StatusOK
	switch action {
	case "":
		out = h.summary(controller)
		if h.out == nil {
			out["result"] = map[string]any{"action": "wait", "code": "LEADER_NOT_CONNECTED", "retryAfterMs": 10}
			break
		}
		for _, c := range h.boots {
			if c.controller == controller && c.state != "failed" {
				b = c
			}
		}
		if b == nil {
			h.seq++
			b = &jobBoot{id: fmt.Sprintf("bootstrap-%d", h.seq), controller: controller, state: "pending"}
			h.boots[b.id] = b
			runtime, _ := body["runtime"].(string)
			forward = map[string]any{"type": "follower.join_requested", "trayId": h.trayID, "controllerId": controller, "runtime": runtime, "bootstrapId": b.id, "attempt": 1, "expiresAt": time.Now().Add(20 * time.Second).UTC().Format(time.RFC3339Nano), "iceServers": []any{}, "trust": "full"}
		}
		out["result"] = map[string]any{"action": "signal", "code": "LEADER_CONNECTED", "bootstrap": b.status()}
		out["iceServers"] = []any{}
	case "poll":
		cursor := 0
		if c, ok := body["cursor"].(float64); ok {
			cursor = int(c)
		}
		var events []map[string]any
		for i, ev := range b.events {
			if i+1 > cursor {
				e := map[string]any{"sequence": i + 1, "sentAt": hubNow()}
				for k, v := range ev {
					e[k] = v
				}
				events = append(events, e)
			}
		}
		out = h.reply(b, controller, events)
	case "answer":
		answer, _ := body["answer"].(map[string]any)
		sdp, _ := answer["sdp"].(string)
		b.state = "connected"
		out = h.reply(b, controller, nil)
		forward = map[string]any{"type": "bootstrap.answer", "trayId": h.trayID, "controllerId": controller, "bootstrapId": b.id, "answer": map[string]any{"type": "answer", "sdp": sdp}}
	case "ice-candidate":
		out = h.reply(b, controller, nil)
		forward = map[string]any{"type": "bootstrap.ice_candidate", "trayId": h.trayID, "controllerId": controller, "bootstrapId": b.id, "candidate": body["candidate"]}
	default:
		status, out = http.StatusConflict, h.reply(b, controller, nil)
	}
	h.mu.Unlock()
	if forward != nil {
		h.toLeader(forward)
	}
	writeHubJSON(w, status, out)
}

func randomToken(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (h *jobHub) created() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.creates
}
