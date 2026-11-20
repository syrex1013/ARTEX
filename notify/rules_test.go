package notify

import (
	"strings"
	"testing"
)

func TestRuleEventsAndFilters(t *testing.T) {
	for _, kind := range []string{EventTaskStatusChanged, EventApprovalRequested, EventChatMessage, EventFindingCreated, EventFindingStatusChanged} {
		s := Snapshot{Kind: kind, EngagementID: 2, TaskID: 3, ThreadID: 4, Context: "team", Severity: "high", Name: "Fix AUTH", ToStatus: "done"}
		f := Filter{Events: []string{kind}, EngagementIDs: []int64{1, 2}, TaskIDs: []int64{3}, Text: []string{"missing", "auth"}}
		if !Match(f, s) {
			t.Fatalf("event did not match: %s", kind)
		}
		f.EngagementIDs = []int64{99}
		if Match(f, s) {
			t.Fatal("fields must combine with AND")
		}
		if kind != EventFindingCreated && Match(Filter{}, s) {
			t.Fatalf("legacy filter accepted %s", kind)
		}
	}
	s := Snapshot{Kind: EventTaskStatusChanged, ToStatus: "done"}
	if !Match(Filter{Events: []string{s.Kind}, TaskStatuses: []string{"failed", "done"}}, s) {
		t.Fatal("status OR failed")
	}
	if Match(Filter{Events: []string{s.Kind}, TaskStatuses: []string{"running"}}, s) {
		t.Fatal("wrong status")
	}
	s = Snapshot{Kind: EventChatMessage, Context: "team", ThreadID: 5}
	if !Match(Filter{Events: []string{s.Kind}, ChatContexts: []string{"team"}, ThreadIDs: []int64{5}}, s) {
		t.Fatal("chat scope failed")
	}
	if Match(Filter{Events: []string{s.Kind}, ChatContexts: []string{"engagement"}}, s) {
		t.Fatal("wrong context")
	}
	for _, f := range []Filter{{Events: []string{"oops"}}, {ChatContexts: []string{"private_ai"}}, {Severities: []string{"hgih"}}, {ThreadIDs: []int64{-1}}} {
		if f.Validate() == nil {
			t.Fatal("invalid filter accepted")
		}
	}
}

func TestTelegramRuleTemplate(t *testing.T) {
	e := Snapshot{Kind: EventChatMessage, Actor: "<admin>&", Summary: "<script>secret</script>", Engagement: "Research", ToStatus: "done"}
	m := Message{Items: []Item{{Event: e, Summary: e.Summary, ToStatus: e.ToStatus, DetailURL: "https://example.test/?x=<value>"}}}
	got, n, err := RenderTelegram("{{event}} {{actor}} {{summary}} {{status}} {{link}}", m)
	if err != nil || n != 1 || strings.Contains(got, "<script>") || !strings.Contains(got, "&lt;admin&gt;&amp;") || !strings.Contains(got, "done") {
		t.Fatalf("escaped render: %q %d %v", got, n, err)
	}
	for _, bad := range []string{"{{unknown}}", "{{summary}", "{{actor}} }}", strings.Repeat("x", 4097)} {
		if ValidateTelegramTemplate(bad) == nil {
			t.Fatalf("accepted %q", bad[:min(len(bad), 30)])
		}
	}
	m.Items[0].Summary = strings.Repeat("<&", 5000)
	got, n, err = RenderTelegram("{{summary}}", m)
	if err != nil || n != 1 || len([]rune(got)) > 4096 || strings.HasSuffix(got, "&") {
		t.Fatalf("invalid bounded render: %d %d %v", len([]rune(got)), n, err)
	}
	legacy := Message{Items: []Item{{Name: "Finding", Summary: "x"}}}
	original, _ := telegramHTML(legacy)
	got, _, _ = RenderTelegram("", legacy)
	if got != original {
		t.Fatal("legacy rendering changed")
	}
}

func TestMixedEventFilterUsesEachEventsFields(t *testing.T) {
	f := Filter{
		Events:       []string{EventFindingCreated, EventChatMessage, EventTaskStatusChanged, EventApprovalRequested},
		TaskStatuses: []string{"paused"}, Severities: []string{"high"}, MinSeverity: "medium",
		AssetIDs: []int64{8}, TaskIDs: []int64{2}, ChatContexts: []string{"team"},
		ThreadIDs: []int64{4}, Text: []string{"urgent"},
	}
	for _, tc := range []struct {
		event Snapshot
		want  bool
	}{
		{Snapshot{Kind: EventFindingCreated, TaskID: 2, Severity: "high", AssetIDs: []int64{8}}, true},
		{Snapshot{Kind: EventFindingCreated, TaskID: 2, Severity: "low"}, false},
		{Snapshot{Kind: EventTaskStatusChanged, TaskID: 2, ToStatus: "paused"}, true},
		{Snapshot{Kind: EventTaskStatusChanged, TaskID: 2, ToStatus: "running"}, false},
		{Snapshot{Kind: EventApprovalRequested, TaskID: 2}, true},
		{Snapshot{Kind: EventChatMessage, Context: "team", ThreadID: 4, Summary: "Urgent update"}, true},
		{Snapshot{Kind: EventChatMessage, Context: "team", ThreadID: 4, Summary: "Routine update"}, false},
	} {
		if got := Match(f, tc.event); got != tc.want {
			t.Errorf("%+v: matches=%t, want %t", tc.event, got, tc.want)
		}
	}
}

func TestDefaultTelegramMixedDigestRendersEachEvent(t *testing.T) {
	m := Message{Batch: true, Items: []Item{
		{Event: Snapshot{Kind: EventFindingCreated}, Name: "Stored finding", Severity: "high"},
		{Event: Snapshot{Kind: EventChatMessage}, Summary: "Review <today>"},
		{Event: Snapshot{Kind: EventTaskStatusChanged}, ToStatus: "paused"},
	}}
	got, kept, err := RenderTelegram("", m)
	if err != nil || kept != 3 {
		t.Fatalf("mixed digest kept=%d err=%v", kept, err)
	}
	for _, value := range []string{"Stored finding", "Review &lt;today&gt;", "paused"} {
		if !strings.Contains(got, value) {
			t.Errorf("missing %q from %q", value, got)
		}
	}
}
