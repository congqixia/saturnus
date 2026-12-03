package report

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"saturnus/internal/store"
)

// Sender is the Lark sending surface the service needs.
type Sender interface {
	Enabled() bool
	SendText(receiveIDType, receiveID, text string) error
}

// RecipientSource labels where a resolved recipient came from.
type RecipientSource string

const (
	SourceStore   RecipientSource = "store"
	SourceEnv     RecipientSource = "env"
	SourceDefault RecipientSource = "default"
)

// Recipient is one resolved notification target.
type Recipient struct {
	Type   string          `json:"type"` // "open_id" | "chat_id"
	ID     string          `json:"id"`
	Source RecipientSource `json:"source"`
}

// recipients resolves the notification targets for one item, per kind first
// non-empty wins: item-specific command-set store recipients, then global
// command-set store recipients, then the env fallback, then the default (DM
// to SATURNUS_COMMAND_ALLOWED_USERS).
func (s *Service) recipients(itemID string) ([]Recipient, error) {
	stored, err := s.st.ReportRecipients()
	if err != nil {
		return nil, err
	}
	var itemDM, itemChat, globalDM, globalChat []string
	for _, r := range stored {
		switch r.Kind {
		case "dm":
			if r.ItemID == itemID && r.ItemID != "" {
				itemDM = append(itemDM, r.Recipient)
			} else if r.ItemID == "" {
				globalDM = append(globalDM, r.Recipient)
			}
		case "chat":
			if r.ItemID == itemID && r.ItemID != "" {
				itemChat = append(itemChat, r.Recipient)
			} else if r.ItemID == "" {
				globalChat = append(globalChat, r.Recipient)
			}
		}
	}
	var out []Recipient
	switch {
	case len(itemDM) > 0:
		for _, id := range itemDM {
			out = append(out, Recipient{Type: "open_id", ID: id, Source: SourceStore})
		}
	case len(globalDM) > 0:
		for _, id := range globalDM {
			out = append(out, Recipient{Type: "open_id", ID: id, Source: SourceStore})
		}
	case len(s.cfg.RecipientOpenIDs) > 0:
		for _, id := range s.cfg.RecipientOpenIDs {
			out = append(out, Recipient{Type: "open_id", ID: id, Source: SourceEnv})
		}
	default:
		for _, id := range s.cfg.CommandAllowedUser {
			out = append(out, Recipient{Type: "open_id", ID: id, Source: SourceDefault})
		}
	}
	switch {
	case len(itemChat) > 0:
		for _, id := range itemChat {
			out = append(out, Recipient{Type: "chat_id", ID: id, Source: SourceStore})
		}
	case len(globalChat) > 0:
		for _, id := range globalChat {
			out = append(out, Recipient{Type: "chat_id", ID: id, Source: SourceStore})
		}
	default:
		for _, id := range s.cfg.RecipientChatIDs {
			out = append(out, Recipient{Type: "chat_id", ID: id, Source: SourceEnv})
		}
	}
	if s.cfg.ReportModeGroups {
		for _, cm := range s.st.ListChatModes() {
			if store.ChatModeFlags(cm.Mode)[store.ChatModeReport] {
				out = append(out, Recipient{Type: "chat_id", ID: cm.ChatID, Source: SourceDefault})
			}
		}
	}
	return out, nil
}

// maxEventsInReport bounds the events rendered into one message so a busy
// window never floods the chat.
const maxEventsInReport = 50

// renderReport renders a bounded, human-readable report grouped by org, newest
// first.
func renderReport(events []Event) string {
	sorted := make([]Event, len(events))
	copy(sorted, events)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Time.After(sorted[j].Time) })

	var b strings.Builder
	b.WriteString("📋 报告：Org 实例变动（changes）\n")
	orgs := map[string]string{}
	for _, e := range sorted {
		orgs[e.OrgID] = e.OrgName
	}
	orgIDs := make([]string, 0, len(orgs))
	for id := range orgs {
		orgIDs = append(orgIDs, id)
	}
	sort.Strings(orgIDs)

	shown := 0
	for _, orgID := range orgIDs {
		name := orgs[orgID]
		if name != "" && name != orgID {
			fmt.Fprintf(&b, "%s（%s）\n", name, orgID)
		} else {
			fmt.Fprintf(&b, "%s\n", orgID)
		}
		for _, e := range sorted {
			if e.OrgID != orgID {
				continue
			}
			if shown >= maxEventsInReport {
				continue
			}
			shown++
			inst := e.InstanceID
			if e.InstanceName != "" && e.InstanceName != inst {
				inst = e.InstanceName + " (" + inst + ")"
			}
			change := e.Change
			if change == "" {
				change = e.Action
			}
			fmt.Fprintf(&b, "· %s %s — %s (%s) status=%s\n",
				e.Time.Local().Format("2006-01-02 15:04:05"), inst, e.Action, change, statusLabel(e.Status))
		}
	}
	if len(sorted) > shown {
		fmt.Fprintf(&b, "… 以及更早的 %d 条（仅展示最新 %d 条）\n", len(sorted)-shown, maxEventsInReport)
	}
	return strings.TrimSpace(b.String())
}

// statusLabel renders the Ops action status (7 = succeeded).
func statusLabel(status int) string {
	if status == 7 {
		return "ok"
	}
	return strconv.Itoa(status)
}
