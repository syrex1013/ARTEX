package notify

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Filter is the contract for the notification_channels.filter JSONB column: the
// filter conditions of a channel instance. All fields are optional, and an absent
// field means "no filtering" — which is exactly the fallback semantics for
// malformed configuration; see ParseFilter.
type Filter struct {
	Events        []string `json:"events,omitempty"`
	EngagementIDs []int64  `json:"engagement_ids,omitempty"`
	TaskStatuses  []string `json:"task_statuses,omitempty"`
	Severities    []string `json:"severities,omitempty"`
	ChatContexts  []string `json:"chat_contexts,omitempty"`
	ThreadIDs     []int64  `json:"thread_ids,omitempty"`
	Text          []string `json:"text,omitempty"`
	// MinSeverity is the minimum severity threshold (low/medium/high/critical);
	// empty = no threshold.
	MinSeverity string `json:"min_severity"`
	// TaskIDs / AssetIDs: an empty array means unrestricted; non-empty requires
	// the event to intersect with it.
	TaskIDs  []int64 `json:"task_ids"`
	AssetIDs []int64 `json:"asset_ids"`
	// VulnClassInclude: empty means accept everything; non-empty requires
	// vulnclass to hit any of the keywords.
	// VulnClassExclude: hitting any keyword excludes the event (exclusion takes
	// precedence over inclusion).
	// Matching is case-insensitive substring — safer than regex: a user
	// misconfiguring a regex cannot silently disable the channel.
	VulnClassInclude []string `json:"vulnclass_include"`
	VulnClassExclude []string `json:"vulnclass_exclude"`
	// OnStatusChange decides whether the channel receives vulnerability
	// status-change events (only meaningful in realtime mode).
	OnStatusChange bool `json:"on_status_change"`
}

// ParseFilter parses a channel's filter configuration.
//
// **It never returns an error.** This is a deliberate design choice: malformed
// filter configuration always degrades to a zero-value Filter (= no filtering =
// everything matches), because for a vulnerability notification system, **pushing
// one extra message is far better than silently dropping a high-severity one**.
// Turning a parse failure into "do not push" would hand the user a channel that
// looks configured but pushes nothing — the worst failure mode of all.
func ParseFilter(raw []byte) Filter {
	var f Filter
	if len(raw) == 0 {
		return f
	}
	// On parse failure f stays at its zero value, i.e. no filtering.
	_ = json.Unmarshal(raw, &f)
	return f
}

// ValidMinSeverity reports whether s is a valid severity threshold (an empty
// string means no threshold).
func ValidMinSeverity(s string) bool {
	if s == "" {
		return true
	}
	_, ok := severityRank[s]
	return ok
}

// Validate checks the **value-restricted** fields of a filter configuration; it
// is called when saving a channel.
//
// Why it must be enforced at write time: Match treats an unknown threshold as
// `rank >= 0`, which is always true — in other words, one typo in min_severity
// ("hgih") makes the filter **silently degrade** into "push everything". This is
// consistent with this package's "rather over-push than miss" trade-off (nothing
// is missed), but the consequence is that the user believes they are doing
// tiered pushing while actually flooding the group with every vulnerability, and
// nothing hints at the misconfiguration. This kind of "silent degradation" is
// exactly what should be blocked at the entry point.
//
// Note that Validate is only used on the **write** path. The read path still
// follows ParseFilter's lenient semantics, so bad values already present in
// historical data do not make the whole channel unreadable.
func (f Filter) Validate() error {
	for _, event := range f.Events {
		if !slices.Contains([]string{EventFindingCreated, EventFindingStatusChanged, EventTaskStatusChanged, EventApprovalRequested, EventChatMessage}, event) {
			return fmt.Errorf("invalid event %q", event)
		}
	}
	for _, value := range f.TaskStatuses {
		if !slices.Contains([]string{"created", "queued", "running", "paused", "done", "failed", "timeout"}, value) {
			return fmt.Errorf("invalid task status %q", value)
		}
	}
	for _, value := range f.ChatContexts {
		if value != "team" && value != "engagement" {
			return fmt.Errorf("invalid chat context %q", value)
		}
	}
	for _, value := range f.Severities {
		if value == "" || !ValidMinSeverity(value) {
			return fmt.Errorf("invalid severity %q", value)
		}
	}
	for _, ids := range [][]int64{f.TaskIDs, f.AssetIDs, f.EngagementIDs, f.ThreadIDs} {
		for _, id := range ids {
			if id <= 0 {
				return fmt.Errorf("IDs must be positive")
			}
		}
	}

	if !ValidMinSeverity(f.MinSeverity) {
		return fmt.Errorf("invalid min_severity %q; valid values: low / medium / high / critical, or empty for no threshold", f.MinSeverity)
	}
	return nil
}

// Match decides whether an event should be delivered to a channel carrying this
// filter.
//
// **It never returns an error**, for the same reason as ParseFilter: any internal
// anomaly is treated as "match". Scope by event family before applying its filters.
func Match(f Filter, s Snapshot) bool {
	if len(f.Events) > 0 {
		// on_status_change still applies alongside an explicit events list
		if !slices.Contains(f.Events, s.Kind) &&
			!(s.Kind == EventFindingStatusChanged && f.OnStatusChange) {
			return false
		}
	} else if s.Kind != EventFindingCreated && !(s.Kind == EventFindingStatusChanged && f.OnStatusChange) {
		return false
	}
	if len(f.EngagementIDs) > 0 && !slices.Contains(f.EngagementIDs, s.EngagementID) {
		return false
	}
	if s.Kind != EventChatMessage && len(f.TaskIDs) > 0 && !slices.Contains(f.TaskIDs, s.TaskID) {
		return false
	}
	switch s.Kind {
	case EventTaskStatusChanged:
		return len(f.TaskStatuses) == 0 || slices.Contains(f.TaskStatuses, s.ToStatus)
	case EventChatMessage:
		return (len(f.ChatContexts) == 0 || slices.Contains(f.ChatContexts, s.Context)) &&
			(len(f.ThreadIDs) == 0 || slices.Contains(f.ThreadIDs, s.ThreadID)) &&
			(len(f.Text) == 0 || containsAnyFold(s.Name+"\n"+s.Summary, f.Text))
	case EventFindingCreated, EventFindingStatusChanged:
		return (len(f.Severities) == 0 || slices.Contains(f.Severities, s.Severity)) &&
			AtLeast(s.Severity, f.MinSeverity) &&
			(len(f.AssetIDs) == 0 || intersectsInt(f.AssetIDs, s.AssetIDs)) &&
			!containsAnyFold(s.VulnClass, f.VulnClassExclude) &&
			(len(f.VulnClassInclude) == 0 || containsAnyFold(s.VulnClass, f.VulnClassInclude))
	}
	return true
}

func intersectsInt(a, b []int64) bool {
	// Linear scan is fine for small sets; both sides are on the order of "a few
	// dozen hand-picked entries", so building a map costs more than it saves.
	for _, v := range b {
		if slices.Contains(a, v) {
			return true
		}
	}
	return false
}

// containsAnyFold reports whether s contains any of the keywords
// (case-insensitive).
func containsAnyFold(s string, keywords []string) bool {
	lower := strings.ToLower(s)
	for _, kw := range keywords {
		kw = strings.ToLower(strings.TrimSpace(kw))
		if kw != "" && strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// ValidateForKind keeps non-finding events on adapters that can render them.
func (f Filter) ValidateForKind(kind string) error {
	if err := f.Validate(); err != nil {
		return err
	}
	if kind != KindTelegram {
		for _, event := range f.Events {
			if event != EventFindingCreated && event != EventFindingStatusChanged {
				return fmt.Errorf("event %q requires Telegram", event)
			}
		}
	}
	return nil
}
