package server

import (
	"context"
	"net/http"
	"sync"
	"time"
)

// 本文件实现"远程桌面控制"的服务端输入通道：
//   - 管理页 POST /api/control/input 把鼠标/键盘事件发到指定学生机；
//   - 学生机通过 GET /api/client/input?id=...&wait=1 长轮询领取事件并注入系统；
//   - 仅允许对"正在被屏幕监测"的学生机发送输入（防止误操作/未授权控制）。

const (
	// inputQueueSize 是单台学生机的输入事件队列长度（超出丢弃最旧以外的多余事件）。
	inputQueueSize = 256
	// inputPollWait 是学生机输入长轮询的挂起上限。
	inputPollWait = 20 * time.Second
	// inputBatchMax 是单次返回给客户端的最大事件数。
	inputBatchMax = 32
	// inputMaxEvents 是管理页单次提交的最大事件数。
	inputMaxEvents = 64
)

// InputEvent 是一条鼠标/键盘输入事件。
// Type 取值：move / down / up / wheel / keydown / keyup / text。
type InputEvent struct {
	Type   string  `json:"t"`
	X      float64 `json:"x,omitempty"`      // 归一化坐标 0..1（相对主屏）
	Y      float64 `json:"y,omitempty"`      // 归一化坐标 0..1
	Button string  `json:"b,omitempty"`      // left / right / middle
	Delta  int     `json:"d,omitempty"`      // 滚轮方向：1 向上，-1 向下
	VK     int     `json:"vk,omitempty"`     // Windows 虚拟键码
	Text   string  `json:"text,omitempty"`   // 要输入的文字（支持中文）
}

// InputHub 按学生机维护输入事件队列，支持长轮询领取。
type InputHub struct {
	mu    sync.Mutex
	chans map[string]chan InputEvent
}

// NewInputHub 创建输入通道。
func NewInputHub() *InputHub {
	return &InputHub{chans: make(map[string]chan InputEvent)}
}

// chanFor 取（或创建）某台学生机的输入队列。
func (h *InputHub) chanFor(id string) chan InputEvent {
	h.mu.Lock()
	defer h.mu.Unlock()
	ch, ok := h.chans[id]
	if !ok {
		ch = make(chan InputEvent, inputQueueSize)
		h.chans[id] = ch
	}
	return ch
}

// Push 把事件放入指定学生机的队列；队列满时丢弃该事件并计入 dropped。
func (h *InputHub) Push(id string, events []InputEvent) (sent, dropped int) {
	ch := h.chanFor(id)
	for _, ev := range events {
		select {
		case ch <- ev:
			sent++
		default:
			dropped++
		}
	}
	return sent, dropped
}

// PopWait 长轮询领取事件：有事件立即返回，否则等待到 wait 超时或 ctx 取消。
func (h *InputHub) PopWait(ctx context.Context, id string, wait time.Duration) []InputEvent {
	ch := h.chanFor(id)
	out := make([]InputEvent, 0, 8)
	// 先非阻塞取走已积压的事件
	for len(out) < inputBatchMax {
		select {
		case ev := <-ch:
			out = append(out, ev)
			continue
		default:
		}
		break
	}
	if len(out) > 0 {
		return out
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case ev := <-ch:
		out = append(out, ev)
	case <-timer.C:
		return out
	case <-ctx.Done():
		return out
	}
	// 把紧随其后的事件一起带回，减少往返次数
	for len(out) < inputBatchMax {
		select {
		case ev := <-ch:
			out = append(out, ev)
		default:
			return out
		}
	}
	return out
}

// ---- HTTP 接口 ----

// controlInputRequest 是管理页发送输入的请求体。
type controlInputRequest struct {
	ID     string       `json:"id"`
	Events []InputEvent `json:"events"`
}

// cleanInputEvent 清洗/校验一条输入事件，返回 false 表示丢弃。
func cleanInputEvent(ev *InputEvent) bool {
	switch ev.Type {
	case "move", "down", "up", "wheel", "keydown", "keyup", "text":
	default:
		return false
	}
	if ev.Type == "text" {
		if ev.Text == "" || len(ev.Text) > 200 {
			return false
		}
		return true
	}
	if ev.Type == "keydown" || ev.Type == "keyup" {
		if ev.VK <= 0 || ev.VK > 255 {
			return false
		}
		return true
	}
	// 鼠标事件
	if ev.X < 0 {
		ev.X = 0
	}
	if ev.X > 1 {
		ev.X = 1
	}
	if ev.Y < 0 {
		ev.Y = 0
	}
	if ev.Y > 1 {
		ev.Y = 1
	}
	switch ev.Button {
	case "", "left", "right", "middle":
	default:
		ev.Button = "left"
	}
	if ev.Delta != 1 && ev.Delta != -1 {
		ev.Delta = 0
	}
	return true
}

// handleControlInput 接收管理页的鼠标/键盘事件并转发给学生机（需鉴权）。
func (s *Server) handleControlInput(w http.ResponseWriter, r *http.Request) {
	var req controlInputRequest
	if err := decodeJSONBody(r, &req); err != nil {
		http.Error(w, `{"error":"请求体格式错误"}`, http.StatusBadRequest)
		return
	}
	if !safeClientID(req.ID) {
		http.Error(w, `{"error":"参数无效"}`, http.StatusBadRequest)
		return
	}
	if len(req.Events) == 0 || len(req.Events) > inputMaxEvents {
		http.Error(w, `{"error":"事件数量无效"}`, http.StatusBadRequest)
		return
	}
	// 仅允许控制正在被屏幕监测的学生机
	if watching, _, _, _ := s.screens.WatchState(req.ID); !watching {
		http.Error(w, `{"error":"该学生机未处于监测/控制状态，请先开始屏幕监测"}`, http.StatusConflict)
		return
	}
	events := make([]InputEvent, 0, len(req.Events))
	for i := range req.Events {
		ev := req.Events[i]
		if cleanInputEvent(&ev) {
			events = append(events, ev)
		}
	}
	if len(events) == 0 {
		http.Error(w, `{"error":"没有有效事件"}`, http.StatusBadRequest)
		return
	}
	sent, dropped := s.inputs.Push(req.ID, events)
	writeJSON(w, map[string]any{"ok": true, "sent": sent, "dropped": dropped})
}

// handleClientInput 学生机长轮询领取输入事件（免鉴权，学生端无管理密码）。
func (s *Server) handleClientInput(w http.ResponseWriter, r *http.Request) {
	id := clientIDFromRequest(r)
	if id == "" {
		http.Error(w, `{"error":"参数无效"}`, http.StatusBadRequest)
		return
	}
	var events []InputEvent
	if r.URL.Query().Get("wait") == "1" {
		events = s.inputs.PopWait(r.Context(), id, inputPollWait)
	} else {
		events = s.inputs.PopWait(r.Context(), id, time.Millisecond)
	}
	if events == nil {
		events = []InputEvent{}
	}
	writeJSON(w, map[string]any{"events": events})
}
