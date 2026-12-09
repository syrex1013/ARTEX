package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func h1Stub(t *testing.T) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/hackers/programs/example/structured_scopes", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":[
			{"attributes":{"asset_identifier":"*.example.com","asset_type":"WILDCARD","eligible_for_submission":true,"eligible_for_bounty":true}},
			{"attributes":{"asset_identifier":"internal.example.com","asset_type":"DOMAIN","eligible_for_submission":false,"eligible_for_bounty":false}},
			{"attributes":{"asset_identifier":"weird","asset_type":"OTHER","eligible_for_submission":true,"eligible_for_bounty":false}}
		]}`)
	})
	mux.HandleFunc("/v1/hackers/programs/example", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":{"attributes":{"name":"Example","handle":"example","policy":"Be nice.\nNo spam."}}}`)
	})
	mux.HandleFunc("/v1/hackers/programs/broken/structured_scopes", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	mux.HandleFunc("/v1/hackers/programs/broken", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	stub := httptest.NewServer(mux)
	t.Cleanup(stub.Close)
	old := hackerOneBaseURL
	hackerOneBaseURL = stub.URL + "/v1"
	t.Cleanup(func() { hackerOneBaseURL = old })
}

func TestHackerOneScopeAndBugs(t *testing.T) {
	s, _ := collaborationFixture(t)
	h1Stub(t)
	_, admin := collaborationUser(t, s, "h1admin", true)

	w := collaborationRequest(s, admin, "POST", "/api/collab/engagements/hackerone/preview", `{"handle":"example"}`)
	if w.Code != 200 {
		t.Fatalf("preview status=%d body=%s", w.Code, w.Body.String())
	}
	var preview struct {
		InCount     int `json:"in_count"`
		OutCount    int `json:"out_count"`
		Unsupported int `json:"unsupported"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.InCount != 1 || preview.OutCount != 1 || preview.Unsupported != 1 {
		t.Fatalf("preview counts=%+v, want in=1 out=1 unsupported=1", preview)
	}

	w = collaborationRequest(s, admin, "POST", "/api/collab/engagements/hackerone/preview", `{"handle":"broken"}`)
	if w.Code != 502 {
		t.Fatalf("broken preview status=%d body=%s, want 502", w.Code, w.Body.String())
	}

	var before int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM engagements WHERE hackerone_handle='broken'`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	w = collaborationRequest(s, admin, "POST", "/api/collab/engagements", `{"name":"Broken H1","hackerone_handle":"broken"}`)
	if w.Code != 502 {
		t.Fatalf("create broken status=%d body=%s, want 502", w.Code, w.Body.String())
	}
	var after int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM engagements WHERE hackerone_handle='broken'`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if before != after {
		t.Fatalf("failed HackerOne load created an engagement row")
	}

	w = collaborationRequest(s, admin, "POST", "/api/collab/engagements", `{"name":"H1 engagement","hackerone_handle":"example"}`)
	if w.Code != 201 {
		t.Fatalf("create status=%d body=%s", w.Code, w.Body.String())
	}
	var created struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.ID <= 0 {
		t.Fatalf("create response=%s err=%v", w.Body.String(), err)
	}
	eid := created.ID

	w = collaborationRequest(s, admin, "GET", fmt.Sprintf("/api/collab/engagements/%d", eid), "")
	if w.Code != 200 {
		t.Fatalf("get engagement status=%d body=%s", w.Code, w.Body.String())
	}
	var eng struct {
		HackerOneHandle string `json:"hackerone_handle"`
		Rules           string `json:"rules"`
		Scope           struct {
			InScope  []any `json:"in_scope"`
			OutScope []any `json:"out_scope"`
		} `json:"scope"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &eng); err != nil {
		t.Fatal(err)
	}
	if eng.HackerOneHandle != "example" || !strings.Contains(eng.Rules, "Be nice") || len(eng.Scope.InScope) != 1 || len(eng.Scope.OutScope) != 1 {
		t.Fatalf("persisted engagement=%+v body=%s", eng, w.Body.String())
	}

	// Bug lifecycle.
	w = collaborationRequest(s, admin, "POST", fmt.Sprintf("/api/collab/engagements/%d/bugs", eid), `{"title":"XSS in login","asset":"https://app.example.com","severity":"high"}`)
	if w.Code != 201 {
		t.Fatalf("create bug status=%d body=%s", w.Code, w.Body.String())
	}
	var bugCreated struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &bugCreated); err != nil || bugCreated.ID <= 0 {
		t.Fatalf("bug create response=%s err=%v", w.Body.String(), err)
	}

	listBugs := func(state string) string {
		path := fmt.Sprintf("/api/collab/engagements/%d/bugs", eid)
		if state != "" {
			path += "?state=" + state
		}
		w := collaborationRequest(s, admin, "GET", path, "")
		if w.Code != 200 {
			t.Fatalf("list bugs %q status=%d body=%s", state, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	if body := listBugs("validating"); !strings.Contains(body, "XSS in login") {
		t.Fatalf("new bug should default to validating: %s", body)
	}
	w = collaborationRequest(s, admin, "PATCH", fmt.Sprintf("/api/collab/engagements/%d/bugs/%d", eid, bugCreated.ID), `{"state":"confirmed"}`)
	if w.Code != 200 {
		t.Fatalf("patch bug status=%d body=%s", w.Code, w.Body.String())
	}
	if body := listBugs("confirmed"); !strings.Contains(body, "XSS in login") {
		t.Fatalf("bug should be confirmed: %s", body)
	}
	if body := listBugs("validating"); strings.Contains(body, "XSS in login") {
		t.Fatalf("bug left validating: %s", body)
	}
	w = collaborationRequest(s, admin, "PATCH", fmt.Sprintf("/api/collab/engagements/%d/bugs/%d", eid, bugCreated.ID), `{"state":"bogus"}`)
	if w.Code != 400 {
		t.Fatalf("bogus state status=%d body=%s, want 400", w.Code, w.Body.String())
	}

	task, err := s.m.pg.CreateTask("finding task", "goal", nil, 0, 300)
	if err != nil {
		t.Fatal(err)
	}
	fid, err := s.m.pg.AddFinding(task.ID, 0, "xss", "XSS", "high", "summary", "evidence", "tester", nil)
	if err != nil {
		t.Fatal(err)
	}
	w = collaborationRequest(s, admin, "PATCH", fmt.Sprintf("/api/collab/engagements/%d/bugs/%d", eid, bugCreated.ID), fmt.Sprintf(`{"finding_id":%d}`, fid))
	if w.Code != 200 {
		t.Fatalf("link finding status=%d body=%s", w.Code, w.Body.String())
	}
	if body := listBugs("confirmed"); !strings.Contains(body, fmt.Sprintf(`"finding_id":%d`, fid)) {
		t.Fatalf("finding not linked: %s", body)
	}
	w = collaborationRequest(s, admin, "PATCH", fmt.Sprintf("/api/collab/engagements/%d/bugs/%d", eid, bugCreated.ID), `{"finding_id":null}`)
	if w.Code != 200 {
		t.Fatalf("unlink finding status=%d body=%s", w.Code, w.Body.String())
	}
	var linked *int64
	if err := s.m.pg.QueryRow(`SELECT finding_id FROM engagement_bugs WHERE id=$1`, bugCreated.ID).Scan(&linked); err != nil {
		t.Fatal(err)
	}
	if linked != nil {
		t.Fatalf("finding_id=%v after unlink, want nil", *linked)
	}
}

func TestBugTemplatesCRUD(t *testing.T) {
	s, _ := collaborationFixture(t)
	_, admin := collaborationUser(t, s, "tmpladmin", true)

	w := collaborationRequest(s, admin, "GET", "/api/bug-templates", "")
	if w.Code != 200 {
		t.Fatalf("list status=%d body=%s", w.Code, w.Body.String())
	}
	for _, starter := range []string{"Reflected XSS", "SQL Injection", "SSRF", "IDOR / Broken Access Control", "Authentication Bypass"} {
		if !strings.Contains(w.Body.String(), starter) {
			t.Fatalf("starter template %q missing: %s", starter, w.Body.String())
		}
	}

	w = collaborationRequest(s, admin, "POST", "/api/bug-templates", `{"name":"My XSS","title":"XSS {where}","severity":"high","state":"validating","details":"steps"}`)
	if w.Code != 201 {
		t.Fatalf("create status=%d body=%s", w.Code, w.Body.String())
	}
	var created struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.ID <= 0 {
		t.Fatalf("create response=%s err=%v", w.Body.String(), err)
	}
	w = collaborationRequest(s, admin, "POST", "/api/bug-templates", `{"name":"My XSS","title":"dup"}`)
	if w.Code != 409 {
		t.Fatalf("duplicate status=%d body=%s, want 409", w.Code, w.Body.String())
	}
	w = collaborationRequest(s, admin, "PATCH", fmt.Sprintf("/api/bug-templates/%d", created.ID), `{"title":"Patched title","severity":"critical"}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Patched title") {
		t.Fatalf("patch status=%d body=%s", w.Code, w.Body.String())
	}
	w = collaborationRequest(s, admin, "PATCH", fmt.Sprintf("/api/bug-templates/%d", created.ID), `{"severity":"bogus"}`)
	if w.Code != 400 {
		t.Fatalf("bogus severity status=%d body=%s, want 400", w.Code, w.Body.String())
	}
	w = collaborationRequest(s, admin, "DELETE", fmt.Sprintf("/api/bug-templates/%d", created.ID), "")
	if w.Code != 200 {
		t.Fatalf("delete status=%d body=%s", w.Code, w.Body.String())
	}
	w = collaborationRequest(s, admin, "DELETE", fmt.Sprintf("/api/bug-templates/%d", created.ID), "")
	if w.Code != 404 {
		t.Fatalf("re-delete status=%d body=%s, want 404", w.Code, w.Body.String())
	}
}
