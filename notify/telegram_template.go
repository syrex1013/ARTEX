package notify

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var telegramPlaceholder = regexp.MustCompile(`\{\{([^{}]*)\}\}`)
var telegramFields = []string{"event", "event_id", "engagement", "engagement_id", "task", "task_id", "thread", "thread_id", "context", "actor", "status", "from_status", "summary", "link"}

// ValidateTelegramTemplate accepts plain text and a fixed set of placeholders.
func ValidateTelegramTemplate(text string) error {
	if len([]rune(text)) > telegramTextLimit {
		return fmt.Errorf("message template exceeds %d characters", telegramTextLimit)
	}
	rest := telegramPlaceholder.ReplaceAllStringFunc(text, func(token string) string {
		name := strings.TrimSpace(token[2 : len(token)-2])
		for _, field := range telegramFields {
			if field == name {
				return ""
			}
		}
		return token
	})
	if strings.Contains(rest, "{{") || strings.Contains(rest, "}}") {
		return fmt.Errorf("unknown or malformed message placeholder")
	}
	return nil
}

// RenderTelegram is shared by preview and delivery so both enforce identical escaping and limits.
func RenderTelegram(text string, m Message) (string, int, error) {
	if err := ValidateTelegramTemplate(text); err != nil {
		return "", 0, err
	}
	defaultFormat := text == ""
	if defaultFormat && !slices.ContainsFunc(m.Items, func(item Item) bool { return !telegramFinding(item) }) {
		body, kept := telegramHTML(m)
		return body, kept, nil
	}
	const defaultText = "{{event}}: {{summary}}\n{{engagement}} {{task}} {{thread}}\n{{actor}} {{status}}\n{{link}}"
	if defaultFormat {
		text = defaultText
	}
	template := telegramEscape(text)
	var parts []string
	for _, item := range m.Items {
		var body string
		if defaultFormat && telegramFinding(item) {
			single := m
			single.Batch = false
			single.Items = []Item{item}
			body, _ = telegramHTML(single)
		} else {
			e := item.Event
			values := map[string]string{"event": e.Kind, "event_id": strconv.FormatInt(e.EventID, 10), "engagement": e.Engagement, "engagement_id": strconv.FormatInt(e.EngagementID, 10), "task": e.Task, "task_id": strconv.FormatInt(e.TaskID, 10), "thread": e.Thread, "thread_id": strconv.FormatInt(e.ThreadID, 10), "context": e.Context, "actor": e.Actor, "status": item.ToStatus, "from_status": item.FromStatus, "summary": item.Summary, "link": item.DetailURL}
			body = telegramPlaceholder.ReplaceAllStringFunc(template, func(token string) string {
				return telegramEscape(values[strings.TrimSpace(token[2:len(token)-2])])
			})
		}
		parts = append(parts, body)
		if runeSize(strings.Join(parts, "\n\n")) > telegramTextLimit {
			if len(parts) > 1 {
				parts = parts[:len(parts)-1]
			}
			break
		}
	}
	return TruncateHTML(strings.Join(parts, "\n\n"), telegramTextLimit), len(parts), nil
}

func telegramFinding(item Item) bool {
	switch item.Event.Kind {
	case "", EventFindingCreated, EventFindingStatusChanged:
		return true
	default:
		return false
	}
}
