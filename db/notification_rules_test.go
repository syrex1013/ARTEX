package db

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/Autumn-27/artex/notify"
	"github.com/google/uuid"
)

func TestNotificationRulesDomainTransactions(t *testing.T) {
	d := notifyTestDB(t)
	ctx := context.Background()
	task, err := d.CreateTask("rule task", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var uid, tid, private int64
	if err = d.QueryRow(`INSERT INTO local_users(username,display_name,password_hash) VALUES($1,'Rule actor','unused') RETURNING id`, uuid.NewString()).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	if err = d.QueryRow(`INSERT INTO discussion_threads(owner_id,title,kind) VALUES($1,'Team rule','discussion') RETURNING id`, uid).Scan(&tid); err != nil {
		t.Fatal(err)
	}
	if err = d.QueryRow(`INSERT INTO discussion_threads(engagement_id,owner_id,title,kind) VALUES(legacy_engagement_id(),$1,'Private','private_ai') RETURNING id`, uid).Scan(&private); err != nil {
		t.Fatal(err)
	}
	count := func(kind string) int {
		t.Helper()
		var n int
		if err := d.QueryRow(`SELECT count(*) FROM notification_events WHERE kind=$1 AND (snapshot->>'task_id'=$2 OR snapshot->>'thread_id'=$3)`, kind, strconv.FormatInt(task.ID, 10), strconv.FormatInt(tid, 10)).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := count(notify.EventTaskStatusChanged)
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`UPDATE tasks SET status='running' WHERE id=$1`, task.ID); err != nil {
		t.Fatal(err)
	}
	tx.Rollback()
	if count(notify.EventTaskStatusChanged) != before {
		t.Fatal("rolled-back status leaked event")
	}
	if err = d.SetStatus(task.ID, "running"); err != nil {
		t.Fatal(err)
	}
	if err = d.SetStatus(task.ID, "running"); err != nil {
		t.Fatal(err)
	}
	if count(notify.EventTaskStatusChanged) != before+1 {
		t.Fatal("status event missing or duplicated")
	}
	for _, change := range []struct {
		update, from, to string
	}{
		{"paused=true, queued=false", "running", "paused"},
		{"paused=false, queued=true", "paused", "queued"},
		{"queued=false", "queued", "running"},
		{"paused=true", "running", "paused"},
		{"paused=false", "paused", "running"},
	} {
		if _, err = d.Exec(`UPDATE tasks SET `+change.update+` WHERE id=$1`, task.ID); err != nil {
			t.Fatal(err)
		}
		var from, to string
		err = d.QueryRow(`SELECT snapshot->>'from_status',snapshot->>'to_status' FROM notification_events
			WHERE kind=$1 AND snapshot->>'task_id'=$2 ORDER BY id DESC LIMIT 1`, notify.EventTaskStatusChanged, strconv.FormatInt(task.ID, 10)).Scan(&from, &to)
		if err != nil || from != change.from || to != change.to {
			t.Fatalf("transition %q: %s to %s, err=%v", change.update, from, to, err)
		}
	}
	if count(notify.EventTaskStatusChanged) != before+6 {
		t.Fatal("pause/admission event missing or duplicated")
	}
	if _, err = d.Exec(`INSERT INTO intercept_pending(task_id,tool_name,tool_input) VALUES($1,'sensitive','{"credential":"do not copy"}')`, strconv.FormatInt(task.ID, 10)); err != nil {
		t.Fatal(err)
	}
	if count(notify.EventApprovalRequested) != 1 {
		t.Fatal("approval event missing")
	}
	client := uuid.NewString()
	for i := 0; i < 2; i++ {
		if _, err = d.Exec(`INSERT INTO discussion_messages(thread_id,author_id,client_id,kind,body) VALUES($1,$2,$3,'human','hello team') ON CONFLICT DO NOTHING`, tid, uid, client); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = d.Exec(`INSERT INTO discussion_messages(thread_id,author_id,client_id,kind,body) VALUES($1,$2,$3,'human','private text')`, private, uid, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	var shared int64
	if err = d.QueryRow(`INSERT INTO discussion_threads(engagement_id,owner_id,title,kind) VALUES(legacy_engagement_id(),$1,'Shared AI','shared_ai') RETURNING id`, uid).Scan(&shared); err != nil {
		t.Fatal(err)
	}
	if _, err = d.Exec(`INSERT INTO discussion_messages(thread_id,author_id,client_id,kind,body) VALUES($1,$2,$3,'human','shared AI secret')`, shared, uid, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	aid := uuid.NewString()
	if _, err = d.Exec(`INSERT INTO discussion_attachments(id,thread_id,author_id,name,body) VALUES($1,$2,$3,'secret.txt','attachment secret')`, aid, tid, uid); err != nil {
		t.Fatal(err)
	}
	if _, err = d.Exec(`INSERT INTO discussion_messages(thread_id,author_id,client_id,kind,body,attachment_id) VALUES($1,$2,$3,'human','attachment secret',$4)`, tid, uid, uuid.NewString(), aid); err != nil {
		t.Fatal(err)
	}
	if count(notify.EventChatMessage) != 1 {
		t.Fatal("chat duplicated")
	}
	var leaked int
	if err = d.QueryRow(`SELECT count(*) FROM notification_events WHERE snapshot::text LIKE '%private text%' OR snapshot::text LIKE '%do not copy%' OR snapshot::text LIKE '%shared AI secret%' OR snapshot::text LIKE '%attachment secret%'`).Scan(&leaked); err != nil || leaked != 0 {
		t.Fatalf("private data leaked: %d %v", leaked, err)
	}
	var snap notify.Snapshot
	var raw []byte
	if err = d.QueryRow(`SELECT snapshot FROM notification_events WHERE kind='chat_message' AND snapshot->>'thread_id'=$1`, strconv.FormatInt(tid, 10)).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &snap); err != nil || snap.EventID == 0 || snap.Actor != "Rule actor" || snap.Context != "team" {
		t.Fatalf("bad snapshot: %+v %v", snap, err)
	}
	// A new rule never receives already recorded pending events.
	ch := newTestChannel(t, d, notify.KindTelegram, NotifyModeRealtime, `{"events":["chat_message"]}`)
	if _, _, err = d.FanOutPendingEvents(ctx, 10000); err != nil {
		t.Fatal(err)
	}
	var deliveries int
	if err = d.QueryRow(`SELECT count(*) FROM notification_deliveries WHERE channel_id=$1`, ch.ID).Scan(&deliveries); err != nil || deliveries != 0 {
		t.Fatalf("backfilled: %d %v", deliveries, err)
	}
	if _, err = d.Exec(`INSERT INTO discussion_messages(thread_id,author_id,client_id,kind,body) VALUES($1,$2,$3,'human','future')`, tid, uid, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, _, err = d.FanOutPendingEvents(ctx, 10000); err != nil {
			t.Fatal(err)
		}
	}
	if err = d.QueryRow(`SELECT count(*) FROM notification_deliveries WHERE channel_id=$1`, ch.ID).Scan(&deliveries); err != nil || deliveries != 1 {
		t.Fatalf("future delivery: %d %v", deliveries, err)
	}
	// Reapply every migration with existing chat and event history.
	if err = applySchemaWithRetry(ctx, d, func(_ time.Duration) {}); err != nil {
		t.Fatal(err)
	}
	if count(notify.EventChatMessage) != 2 {
		t.Fatal("migration changed history")
	}
}
