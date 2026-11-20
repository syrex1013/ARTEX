package server

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestTeamChatContractsAndRevocation(t *testing.T) {
	s, _ := collaborationFixture(t)
	a, at := collaborationUser(t, s, "team-a", false)
	b, bt := collaborationUser(t, s, "team-b", false)
	create := collaborationRequest(s, at, http.MethodPost, "/api/collab/team/threads", `{"title":"shared"}`)
	if create.Code != http.StatusCreated && create.Code != http.StatusOK {
		t.Fatalf("create=%d %s", create.Code, create.Body.String())
	}
	var threadID int64
	if err := s.m.pg.QueryRow(`SELECT id FROM discussion_threads WHERE engagement_id IS NULL ORDER BY id DESC LIMIT 1`).Scan(&threadID); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/api/collab/team/threads/%d/messages", threadID)
	client := uuid.NewString()
	for i := 0; i < 2; i++ {
		w := collaborationRequest(s, bt, http.MethodPost, path, fmt.Sprintf(`{"body":"hello","client_id":%q}`, client))
		if w.Code != http.StatusCreated {
			t.Fatalf("message=%d %s", w.Code, w.Body.String())
		}
	}
	var count int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM discussion_messages WHERE thread_id=$1`, threadID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("duplicate count=%d", count)
	}
	attachment := uuid.NewString()
	if _, err := s.m.pg.Exec(`INSERT INTO discussion_attachments(id,thread_id,author_id,name,body) VALUES($1,$2,$3,'x.txt','x')`, attachment, threadID, a); err != nil {
		t.Fatal(err)
	}
	download := collaborationRequest(s, bt, http.MethodGet, fmt.Sprintf("/api/collab/team/threads/%d/attachments/%s", threadID, attachment), "")
	if download.Code != http.StatusOK || download.Body.String() != "x" {
		t.Fatalf("download=%d body=%q", download.Code, download.Body.String())
	}
	upload := collaborationRequest(s, bt, "POST", fmt.Sprintf("/api/collab/team/threads/%d/attachments?name=upload.txt", threadID), "uploaded bytes")
	if upload.Code != 200 {
		t.Fatalf("upload=%d %s", upload.Code, upload.Body.String())
	}
	for page := 1; page <= 2; page++ {
		w := collaborationRequest(s, bt, "GET", fmt.Sprintf("/api/collab/team/threads/%d/attachments?limit=1&page=%d", threadID, page), "")
		var attachments []struct{ ID string }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &attachments) != nil || len(attachments) != 1 {
			t.Fatalf("attachment page %d=%d %s", page, w.Code, w.Body.String())
		}
	}
	var other int64
	if err := s.m.pg.QueryRow(`INSERT INTO discussion_threads(owner_id,title,kind) VALUES($1,'Other','discussion') RETURNING id`, a).Scan(&other); err != nil {
		t.Fatal(err)
	}
	if w := collaborationRequest(s, bt, "GET", fmt.Sprintf("/api/collab/team/threads/%d/attachments/%s", other, attachment), ""); w.Code != 404 {
		t.Fatalf("wrong-thread download=%d", w.Code)
	}
	wrong := fmt.Sprintf(`{"body":"wrong attachment","client_id":%q,"attachment_id":%q}`, uuid.NewString(), attachment)
	if w := collaborationRequest(s, bt, "POST", fmt.Sprintf("/api/collab/team/threads/%d/messages", other), wrong); w.Code != 409 {
		t.Fatalf("wrong-thread association=%d", w.Code)
	}
	for page := 1; page <= 2; page++ {
		w := collaborationRequest(s, bt, "GET", fmt.Sprintf("/api/collab/team/threads?limit=1&page=%d", page), "")
		var threads []struct{ ID int64 }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &threads) != nil || len(threads) != 1 {
			t.Fatalf("thread page %d=%d %s", page, w.Code, w.Body.String())
		}
	}
	if _, err := s.m.pg.Exec(`UPDATE local_users SET enabled=false WHERE id=$1`, b); err != nil {
		t.Fatal(err)
	}
	if w := collaborationRequest(s, bt, http.MethodGet, "/api/collab/team/threads", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("disabled=%d", w.Code)
	}
	if _, err := s.m.pg.Exec(`UPDATE local_users SET enabled=true WHERE id=$1`, b); err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.Exec(`UPDATE user_sessions SET revoked_at=$2 WHERE user_id=$1`, b, time.Now()); err != nil {
		t.Fatal(err)
	}
	if w := collaborationRequest(s, bt, http.MethodGet, "/api/collab/team/threads", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("revoked=%d", w.Code)
	}
	_ = at
}

func TestTeamChatStreamReconnectAndMembershipRevocation(t *testing.T) {
	s, _ := collaborationFixture(t)
	a, at := collaborationUser(t, s, "stream-a", false)
	b, bt := collaborationUser(t, s, "stream-b", false)
	server := httptest.NewServer(s.Handler())
	defer server.Close()
	create := func(path string) int64 {
		t.Helper()
		w := collaborationRequest(s, at, "POST", path, `{"title":"Live","kind":"discussion"}`)
		var result struct{ ID int64 }
		if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.ID == 0 {
			t.Fatalf("thread=%d %s", w.Code, w.Body.String())
		}
		return result.ID
	}
	tid := create("/api/collab/team/threads")
	base := fmt.Sprintf("/api/collab/team/threads/%d", tid)
	stream := func(path, token, last string) (<-chan string, context.CancelFunc) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		req, _ := http.NewRequestWithContext(ctx, "GET", server.URL+path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		if last != "" {
			req.Header.Set("Last-Event-ID", last)
		}
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		if response.StatusCode != 200 {
			response.Body.Close()
			cancel()
			t.Fatalf("stream=%d", response.StatusCode)
		}
		lines := make(chan string, 100)
		go func() {
			defer response.Body.Close()
			defer close(lines)
			scanner := bufio.NewScanner(response.Body)
			for scanner.Scan() {
				select {
				case lines <- scanner.Text():
				case <-ctx.Done():
					return
				}
			}
		}()
		return lines, cancel
	}
	send := func(text string) {
		t.Helper()
		w := collaborationRequest(s, bt, "POST", base+"/messages", fmt.Sprintf(`{"body":%q,"client_id":%q}`, text, uuid.NewString()))
		if w.Code != 201 {
			t.Fatalf("send=%d %s", w.Code, w.Body.String())
		}
	}
	receive := func(lines <-chan string, want string) string {
		t.Helper()
		timer := time.NewTimer(4 * time.Second)
		defer timer.Stop()
		id := ""
		for {
			select {
			case line, ok := <-lines:
				if !ok {
					t.Fatal("stream closed before message")
				}
				if strings.HasPrefix(line, "id: ") {
					id = strings.TrimPrefix(line, "id: ")
				}
				if strings.HasPrefix(line, "data: ") {
					if !strings.Contains(line, want) {
						t.Fatalf("unexpected replay %s", line)
					}
					return id
				}
			case <-timer.C:
				t.Fatal("stream message timeout")
			}
		}
	}
	closed := func(lines <-chan string) {
		t.Helper()
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		for {
			select {
			case line, ok := <-lines:
				if !ok {
					return
				}
				if strings.HasPrefix(line, "data:") {
					t.Fatalf("message after revocation: %s", line)
				}
			case <-timer.C:
				t.Fatal("revoked stream remained open")
			}
		}
	}
	lines, cancel := stream(base+"/events", at, "")
	send("first live")
	cursor := receive(lines, "first live")
	cancel()
	lines, cancel = stream(base+"/events", at, cursor)
	defer cancel()
	send("after reconnect")
	receive(lines, "after reconnect")
	if _, err := s.m.pg.Exec(`UPDATE user_sessions SET revoked_at=now() WHERE user_id=$1`, a); err != nil {
		t.Fatal(err)
	}
	closed(lines)
	// Engagement streams also stop when membership is removed.
	eid := collaborationEngagement(t, s, "Restricted", b, "viewer")
	if _, err := s.m.pg.Exec(`INSERT INTO engagement_members VALUES($1,$2,'viewer')`, eid, a); err != nil {
		t.Fatal(err)
	}
	_, at = collaborationUser(t, s, "stream-c", false)
	var c int64
	if err := s.m.pg.QueryRow(`SELECT id FROM local_users WHERE username='stream-c'`).Scan(&c); err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.Exec(`INSERT INTO engagement_members VALUES($1,$2,'viewer')`, eid, c); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/api/collab/engagements/%d/threads", eid)
	restricted := create(path)
	lines, cancel = stream(fmt.Sprintf("%s/%d/events", path, restricted), at, "")
	defer cancel()
	if _, err := s.m.pg.Exec(`DELETE FROM engagement_members WHERE engagement_id=$1 AND user_id=$2`, eid, c); err != nil {
		t.Fatal(err)
	}
	closed(lines)
	// Team and engagement thread IDs cannot be used in each other's routes.
	for _, path := range []string{fmt.Sprintf("/api/collab/team/threads/%d/messages", restricted), fmt.Sprintf("/api/collab/engagements/%d/threads/%d/messages", eid, tid)} {
		if w := collaborationRequest(s, bt, "GET", path, ""); w.Code != 404 {
			t.Fatalf("isolation=%d", w.Code)
		}
	}
}
