package server

import (
	"context"
	"encoding/json"
	"github.com/Autumn-27/artex/notify"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestNotificationRulePreviewAuthorization(t *testing.T) {
	s, _ := collaborationFixture(t)
	_, admin := collaborationUser(t, s, "rule-admin", true)
	_, viewer := collaborationUser(t, s, "rule-viewer", false)
	body := `{"template":"{{event}} {{actor}} {{summary}} {{status}}","snapshot":{"kind":"chat_message","actor":"<actor>","summary":"A&B","to_status":"done"}}`
	for _, token := range []string{"", viewer} {
		w := collaborationRequest(s, token, "POST", "/api/notify/preview", body)
		if w.Code != 401 && w.Code != 404 {
			t.Fatalf("preview access=%d", w.Code)
		}
	}
	w := collaborationRequest(s, admin, "POST", "/api/notify/preview", body)
	var result map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if w.Code != 200 || !strings.Contains(result["html"], "&lt;actor&gt; A&amp;B done") {
		t.Fatalf("preview=%d %s", w.Code, w.Body.String())
	}
	w = collaborationRequest(s, admin, "POST", "/api/notify/preview", `{"template":"{{unknown}}"}`)
	if w.Code != 400 {
		t.Fatalf("unknown placeholder=%d", w.Code)
	}
}

func TestNotificationRuleTelegramDelivery(t *testing.T) {
	f := newNotifyFixture(t)
	var mu sync.Mutex
	var texts []string
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Text string `json:"text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		mu.Lock()
		texts = append(texts, payload.Text)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"ok":true}`))
	}))
	defer receiver.Close()
	kinds := []string{notify.EventFindingCreated, notify.EventFindingStatusChanged, notify.EventTaskStatusChanged, notify.EventApprovalRequested, notify.EventChatMessage}
	channels := make([]int64, 2)
	for i := range channels {
		channels[i] = f.createChannel(t, map[string]any{"name": "Rule", "kind": notify.KindTelegram, "config": map[string]any{"bot_token": "fake-test-token", "chat_id": "same-destination", "base_url": receiver.URL, "message_template": "{{event}} {{actor}} {{summary}} {{status}}"}, "filter": notify.Filter{Events: kinds}})
	}
	for _, kind := range kinds {
		if _, err := f.pg.AddNotificationEvent(context.Background(), kind, 0, notify.Snapshot{Kind: kind, Actor: "<actor>", Summary: "A&B", ToStatus: "done"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range channels {
		f.deliver(t, id, "https://example.test")
		f.deliver(t, id, "https://example.test")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(texts) != len(kinds)*2 {
		t.Fatalf("deliveries=%d", len(texts))
	}
	for _, text := range texts {
		if !strings.Contains(text, "&lt;actor&gt; A&amp;B done") {
			t.Fatalf("bad payload %q", text)
		}
	}
	bad := map[string]any{"name": "Bad", "kind": notify.KindTelegram, "config": map[string]any{"bot_token": "fake", "chat_id": "x", "message_template": "{{unknown}}"}}
	raw, _ := json.Marshal(bad)
	if w := f.request("POST", "/api/notify/channels", string(raw)); w.Code != 400 {
		t.Fatalf("invalid template save=%d", w.Code)
	}
}

func TestNotificationChatRedactsCredentials(t *testing.T) {
	f := newNotifyFixture(t)
	if _, err := f.pg.Exec(`INSERT INTO task_credentials(task_id,domain,username,password) VALUES($1,'example.test','test-user','known-private-value')`, f.taskID); err != nil {
		t.Fatal(err)
	}
	item, err := f.n.itemFor(context.Background(), notify.Snapshot{Kind: notify.EventChatMessage, Name: "Thread", Summary: "known-private-value\nAuthorization: Bearer pasted-private-value\npassword=another-private-value"}, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"known-private-value", "pasted-private-value", "another-private-value"} {
		if strings.Contains(item.Summary, secret) {
			t.Fatalf("credential survived redaction")
		}
	}
	if !strings.Contains(item.Summary, "[REDACTED]") {
		t.Fatal("redaction not visible")
	}
}
