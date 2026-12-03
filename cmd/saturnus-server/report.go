package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"saturnus/internal/report"
	"saturnus/internal/review"
)

// reportConfig loads the report module configuration from the environment.
// The watched items themselves come from the store (report_items); only the
// module-level fallbacks (interval, collectors, recipients, Ops token/base)
// are read here.
func reportConfig() (report.Config, error) {
	return report.Load()
}

// reportStatusAPI serves the same status payload as /sat report status.
func (s *server) reportStatusAPI(w http.ResponseWriter, r *http.Request) {
	if s.reports == nil {
		writeError(w, http.StatusNotFound, fmt.Errorf("report module not configured"))
		return
	}
	writeJSON(w, http.StatusOK, s.reports.Status())
}

// reportCommand handles /sat report [status|item|preview|recipients ...]. A
// bare /sat report runs one manual pass now and replies with a summary.
func (s *server) reportCommand(fields []string, text string, msg review.MessageContext) botReply {
	if s.reports == nil {
		return botReply{text: "Report module is not configured."}
	}
	if len(fields) < 3 {
		return s.reportRunNow()
	}
	switch fields[2] {
	case "status":
		return s.reportStatusReply()
	case "item":
		return s.reportItemCommand(fields, msg)
	case "preview":
		return s.reportPreviewCommand(fields)
	case "skip":
		return s.reportSkipCommand(fields, msg)
	case "recipients":
		return s.reportRecipientsCommand(fields, msg)
	default:
		return botReply{text: "Usage: /sat report [status|item|preview|skip|recipients [add|rm] ...]"}
	}
}

// reportRunNow executes one manual pass over every configured item and
// collector, reusing the same watermark/dedup machinery as the scheduler so
// already-sent events are not re-notified.
func (s *server) reportRunNow() botReply {
	if !s.reports.Enabled() {
		return botReply{text: "Report module is disabled (set SATURNUS_REPORT_ENABLED=1 to enable)."}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	res, err := s.reports.RunOnce(ctx, nil)
	if err != nil {
		return botReply{text: "Report pass failed: " + err.Error()}
	}
	return botReply{text: fmt.Sprintf("Report pass done: items=%d collected=%d sent=%d recipients=%d",
		res.Items, res.Collected, res.Sent, res.Recipients)}
}

// reportStatusReply renders the module state: switch, interval, collectors,
// items (with credential config), command-set recipients (with their item
// scope), each item's resolved recipients (with source), and watermarks.
func (s *server) reportStatusReply() botReply {
	st := s.reports.Status()
	var b strings.Builder
	b.WriteString("📋 report 模块\n")
	fmt.Fprintf(&b, "enabled=%v interval=%s collectors=%s\n",
		st.Enabled, st.Interval, strings.Join(st.Collectors, ", "))
	if len(st.Items) > 0 {
		b.WriteString("items:\n")
		for _, it := range st.Items {
			cred := "token: none"
			if it.OpsTokenEnv != "" {
				cred = "ops_token_env=" + it.OpsTokenEnv
			} else if it.HasOpsToken {
				cred = "ops_token: set (hidden)"
			}
			if !it.TokenOK {
				cred += " ⚠ no token resolves"
			}
			if it.OpsBase != "" {
				cred += " base=" + it.OpsBase
			}
			fmt.Fprintf(&b, "· %s/%s %s (added_by=%s)\n", it.Collector, it.ItemID, cred, emptyOr(it.AddedBy, "?"))
		}
	} else {
		b.WriteString("items: none (add via /sat report item add)\n")
	}
	if len(st.Recipients) > 0 {
		b.WriteString("recipients (store):\n")
		for _, r := range st.Recipients {
			fmt.Fprintf(&b, "· %s %s %s (added_by=%s)\n",
				itemScopeLabel(r.ItemID), r.Kind, r.Recipient, emptyOr(r.AddedBy, "?"))
		}
	} else {
		b.WriteString("recipients (store): none\n")
	}
	if len(st.Resolved) > 0 {
		b.WriteString("resolved per item:\n")
		for _, o := range st.Resolved {
			fmt.Fprintf(&b, "· %s →", o.ItemID)
			if len(o.Recipients) == 0 {
				b.WriteString(" none\n")
				continue
			}
			var parts []string
			for _, r := range o.Recipients {
				parts = append(parts, fmt.Sprintf("%s %s (%s)", r.Type, r.ID, r.Source))
			}
			fmt.Fprintf(&b, " %s\n", strings.Join(parts, ", "))
		}
	} else {
		b.WriteString("resolved per item: none\n")
	}
	if len(st.Skips) > 0 {
		b.WriteString("skip rules:\n")
		for _, sk := range st.Skips {
			fmt.Fprintf(&b, "· %s/%s (added_by=%s)\n", sk.Collector, sk.Action, emptyOr(sk.AddedBy, "?"))
		}
	} else {
		b.WriteString("skip rules: none\n")
	}
	if len(st.Watermarks) > 0 {
		b.WriteString("watermarks:\n")
		for _, w := range st.Watermarks {
			fmt.Fprintf(&b, "· %s/%s last_after=%s\n", w.ItemID, w.Collector, w.LastAfter.UTC().Format(time.RFC3339))
		}
	} else {
		b.WriteString("watermarks: none yet (the first pass records them)\n")
	}
	return botReply{text: strings.TrimSpace(b.String())}
}

// reportItemCommand handles /sat report item [list|add|rm ...]; the bare form
// lists all items.
func (s *server) reportItemCommand(fields []string, msg review.MessageContext) botReply {
	if len(fields) < 4 || fields[3] == "list" {
		return s.reportItemListReply(fields)
	}
	switch fields[3] {
	case "add":
		return s.reportItemAdd(fields, msg)
	case "rm":
		return s.reportItemRemove(fields)
	default:
		return botReply{text: "Usage: /sat report item [list [collector]] | add <collector> <item_id> [--ops-token-env NAME] [--ops-token VALUE] [--ops-base URL] | rm <collector> <item_id>"}
	}
}

// reportItemListReply lists the stored items grouped by collector. Token
// values are never rendered.
func (s *server) reportItemListReply(fields []string) botReply {
	views := s.reports.ItemViews()
	only := ""
	if len(fields) >= 4 && fields[3] == "list" && len(fields) >= 5 {
		only = fields[4]
	}
	if len(views) == 0 {
		return botReply{text: "No report items. Add one: /sat report item add changes <org_id> [--ops-token-env NAME]"}
	}
	var b strings.Builder
	b.WriteString("📋 report items（store）\n")
	for _, it := range views {
		if only != "" && it.Collector != only {
			continue
		}
		cred := "token: none"
		if it.OpsTokenEnv != "" {
			cred = "ops_token_env=" + it.OpsTokenEnv
		} else if it.HasOpsToken {
			cred = "ops_token: set (hidden)"
		}
		if it.OpsBase != "" {
			cred += " base=" + it.OpsBase
		}
		fmt.Fprintf(&b, "%s/%s %s (added_by=%s %s)\n", it.Collector, it.ItemID, cred,
			emptyOr(it.AddedBy, "?"), it.CreatedAt.Local().Format("2006-01-02 15:04:05"))
	}
	return botReply{text: strings.TrimSpace(b.String())}
}

// reportItemAdd validates and stores a collector item. Flags:
// --ops-token-env NAME references an environment variable (the token stays in
// the process env); --ops-token VALUE stores a literal; --ops-base URL
// overrides the Ops base. A literal token is never echoed back.
func (s *server) reportItemAdd(fields []string, msg review.MessageContext) botReply {
	if len(fields) < 6 {
		return botReply{text: "Usage: /sat report item add <collector> <item_id> [--ops-token-env NAME] [--ops-token VALUE] [--ops-base URL]"}
	}
	collector, itemID := fields[4], fields[5]
	if !s.reports.SupportsCollector(collector) {
		return botReply{text: "Unknown report collector " + collector + " (configured: " + strings.Join(s.reports.Status().Collectors, ", ") + ")"}
	}
	if strings.TrimSpace(itemID) == "" {
		return botReply{text: "item_id must not be empty."}
	}
	envRef, token, base, errMsg := parseReportItemFlags(fields[6:])
	if errMsg != "" {
		return botReply{text: errMsg}
	}
	if token != "" && envRef != "" {
		return botReply{text: "Set either --ops-token-env or --ops-token, not both."}
	}
	added, err := s.store.AddReportItem(collector, itemID, envRef, token, base, msg.SenderOpenID)
	if err != nil {
		return botReply{text: "Failed to add item: " + err.Error()}
	}
	if !added {
		return botReply{text: "Item already present: " + collector + "/" + itemID}
	}
	tokenOK := false
	switch {
	case envRef != "":
		tokenOK = os.Getenv(envRef) != ""
	case token != "":
		tokenOK = true // the literal token is stored
	default:
		tokenOK = os.Getenv("SATURNUS_REPORT_OPS_TOKEN") != "" || os.Getenv("CHIRON_OPS_TOKEN") != ""
	}
	warn := ""
	if !tokenOK {
		warn = " ⚠ no Ops token resolves for this item yet"
	}
	return botReply{text: fmt.Sprintf("Item added: %s/%s%s", collector, itemID, warn)}
}

// parseReportItemFlags parses --flag value and --flag=value tokens after the
// positional item args. The literal token is returned to the caller only.
func parseReportItemFlags(rest []string) (envRef, token, base, errMsg string) {
	for i := 0; i < len(rest); i++ {
		arg := rest[i]
		name, value, hasEq := arg, "", false
		if idx := strings.IndexByte(arg, '='); idx >= 0 {
			name, value, hasEq = arg[:idx], arg[idx+1:], true
		}
		switch name {
		case "--ops-token-env":
			if !hasEq {
				i++
				if i >= len(rest) {
					return "", "", "", "--ops-token-env needs a value"
				}
				value = rest[i]
			}
			envRef = value
		case "--ops-token":
			if !hasEq {
				i++
				if i >= len(rest) {
					return "", "", "", "--ops-token needs a value"
				}
				value = rest[i]
			}
			token = value
		case "--ops-base":
			if !hasEq {
				i++
				if i >= len(rest) {
					return "", "", "", "--ops-base needs a value"
				}
				value = rest[i]
			}
			base = value
		default:
			return "", "", "", "Unknown item flag: " + arg
		}
	}
	return envRef, token, base, ""
}

// reportItemRemove deletes a stored item.
func (s *server) reportItemRemove(fields []string) botReply {
	if len(fields) < 6 {
		return botReply{text: "Usage: /sat report item rm <collector> <item_id>"}
	}
	removed, err := s.store.RemoveReportItem(fields[4], fields[5])
	if err != nil {
		return botReply{text: "Failed to remove item: " + err.Error()}
	}
	if !removed {
		return botReply{text: "No stored item: " + fields[4] + "/" + fields[5]}
	}
	return botReply{text: "Removed item: " + fields[4] + "/" + fields[5]}
}

// reportSkipCommand handles /sat report skip [list|add|rm ...]; the bare form
// lists all skip rules. A skip rule drops events of one action type (exact
// match) for every item of a collector — the report is rendered/sent without
// them, and they never touch dedup or the watermark.
func (s *server) reportSkipCommand(fields []string, msg review.MessageContext) botReply {
	if len(fields) < 4 || fields[3] == "list" {
		return s.reportSkipListReply(fields)
	}
	switch fields[3] {
	case "add":
		return s.reportSkipAdd(fields, msg)
	case "rm":
		return s.reportSkipRemove(fields)
	default:
		return botReply{text: "Usage: /sat report skip [list [collector]] | add <collector> <action> | rm <collector> <action>"}
	}
}

// reportSkipListReply lists the command-set skip rules grouped by collector.
func (s *server) reportSkipListReply(fields []string) botReply {
	skips, err := s.store.ReportSkipsAll()
	if err != nil {
		return botReply{text: "Failed to list skip rules: " + err.Error()}
	}
	only := ""
	if len(fields) >= 4 && fields[3] == "list" && len(fields) >= 5 {
		only = fields[4]
	}
	if len(skips) == 0 {
		return botReply{text: "No skip rules. Add one: /sat report skip add changes <action>"}
	}
	var b strings.Builder
	b.WriteString("📋 report 跳过规则（store，per collector）\n")
	for _, sk := range skips {
		if only != "" && sk.Collector != only {
			continue
		}
		fmt.Fprintf(&b, "%s: %s (added_by=%s %s)\n", sk.Collector, sk.Action,
			emptyOr(sk.AddedBy, "?"), sk.CreatedAt.Local().Format("2006-01-02 15:04:05"))
	}
	return botReply{text: strings.TrimSpace(b.String())}
}

// reportSkipAdd stores one action-type skip rule for a collector.
func (s *server) reportSkipAdd(fields []string, msg review.MessageContext) botReply {
	if len(fields) < 6 {
		return botReply{text: "Usage: /sat report skip add <collector> <action>"}
	}
	collector, action := fields[4], fields[5]
	if !s.reports.SupportsCollector(collector) {
		return botReply{text: "Unknown report collector " + collector + " (configured: " + strings.Join(s.reports.Status().Collectors, ", ") + ")"}
	}
	if strings.TrimSpace(action) == "" {
		return botReply{text: "action must not be empty."}
	}
	added, err := s.store.AddReportSkip(collector, action, msg.SenderOpenID)
	if err != nil {
		return botReply{text: "Failed to add skip rule: " + err.Error()}
	}
	if !added {
		return botReply{text: "Skip rule already present: " + collector + "/" + action}
	}
	return botReply{text: "Skip rule added: " + collector + "/" + action + "（作用于 " + collector + " 的所有 item）"}
}

// reportSkipRemove deletes a stored skip rule.
func (s *server) reportSkipRemove(fields []string) botReply {
	if len(fields) < 6 {
		return botReply{text: "Usage: /sat report skip rm <collector> <action>"}
	}
	removed, err := s.store.RemoveReportSkip(fields[4], fields[5])
	if err != nil {
		return botReply{text: "Failed to remove skip rule: " + err.Error()}
	}
	if !removed {
		return botReply{text: "No stored skip rule: " + fields[4] + "/" + fields[5]}
	}
	return botReply{text: "Removed skip rule: " + fields[4] + "/" + fields[5]}
}

// reportPreviewCommand handles /sat report preview <collector> <item_id>
// --since <RFC3339> [--until <RFC3339>]: collects the item over an explicit
// window and renders the report to the invoking chat. It never sends to
// recipients and never advances watermarks or dedup keys, so iterating on the
// output format is safe — the scheduler still owns delivery.
func (s *server) reportPreviewCommand(fields []string) botReply {
	if !s.reports.Enabled() {
		return botReply{text: "Report module is disabled (set SATURNUS_REPORT_ENABLED=1 to enable)."}
	}
	if len(fields) < 7 {
		return botReply{text: "Usage: /sat report preview <collector> <item_id> --since <RFC3339> [--until <RFC3339>]"}
	}
	collector, itemID := fields[3], fields[4]
	if !s.reports.SupportsCollector(collector) {
		return botReply{text: "Unknown report collector " + collector + " (configured: " + strings.Join(s.reports.Status().Collectors, ", ") + ")"}
	}
	sinceStr, untilStr, errMsg := parseReportWindowFlags(fields[5:])
	if errMsg != "" {
		return botReply{text: errMsg}
	}
	since, err := time.Parse(time.RFC3339, sinceStr)
	if err != nil {
		return botReply{text: "--since must be RFC3339 (e.g. 2026-11-20T00:00:00Z): " + err.Error()}
	}
	until := time.Now().UTC()
	if untilStr != "" {
		if until, err = time.Parse(time.RFC3339, untilStr); err != nil {
			return botReply{text: "--until must be RFC3339 (e.g. 2026-11-21T00:00:00Z): " + err.Error()}
		}
	}
	if !until.After(since) {
		return botReply{text: "--until must be after --since"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	events, text, err := s.reports.PreviewItem(ctx, collector, itemID, since, until)
	if err != nil {
		return botReply{text: "Preview failed: " + err.Error()}
	}
	window := fmt.Sprintf("%s ~ %s", since.Local().Format("2006-01-02 15:04:05"), until.Local().Format("2006-01-02 15:04:05"))
	if len(events) == 0 {
		return botReply{text: fmt.Sprintf("预览 %s/%s：%s 窗口内无事件", collector, itemID, window)}
	}
	return botReply{text: fmt.Sprintf("预览 %s/%s：%s（%d 条，只读未发送）\n\n%s", collector, itemID, window, len(events), text)}
}

// parseReportWindowFlags parses --since/--until tokens (both `--flag value`
// and `--flag=value` forms). --since is required.
func parseReportWindowFlags(rest []string) (since, until, errMsg string) {
	for i := 0; i < len(rest); i++ {
		arg := rest[i]
		name, value, hasEq := arg, "", false
		if idx := strings.IndexByte(arg, '='); idx >= 0 {
			name, value, hasEq = arg[:idx], arg[idx+1:], true
		}
		switch name {
		case "--since":
			if !hasEq {
				i++
				if i >= len(rest) {
					return "", "", "--since needs a value"
				}
				value = rest[i]
			}
			if since != "" {
				return "", "", "duplicate --since"
			}
			since = value
		case "--until":
			if !hasEq {
				i++
				if i >= len(rest) {
					return "", "", "--until needs a value"
				}
				value = rest[i]
			}
			if until != "" {
				return "", "", "duplicate --until"
			}
			until = value
		default:
			return "", "", "Unknown preview flag: " + arg
		}
	}
	if since == "" {
		return "", "", "--since is required (RFC3339)"
	}
	return since, until, ""
}

// reportRecipientsCommand handles /sat report recipients [add|rm ...] and the
// bare listing form. An item_id argument scopes the recipient to one item
// (recognized by its org- prefix for the changes collector); without it the
// recipient is global.
func (s *server) reportRecipientsCommand(fields []string, msg review.MessageContext) botReply {
	if len(fields) == 3 {
		return s.reportRecipientsListReply()
	}
	if len(fields) < 5 {
		return botReply{text: "Usage: /sat report recipients add|rm dm|chat [item_id] <target>"}
	}
	switch fields[3] {
	case "add":
		switch fields[4] {
		case "dm":
			return s.reportRecipientAddDM(fields, msg)
		case "chat":
			return s.reportRecipientAddChat(fields, msg)
		default:
			return botReply{text: "Usage: /sat report recipients add dm [item_id] <@user|ou_xxx> or add chat [item_id] [chat_id]"}
		}
	case "rm":
		switch fields[4] {
		case "dm":
			return s.reportRecipientRemoveFrom(fields, msg, "dm")
		case "chat":
			return s.reportRecipientRemoveFrom(fields, msg, "chat")
		default:
			return botReply{text: "Usage: /sat report recipients rm dm [item_id] <ou_xxx> or rm chat [item_id] <chat_id>"}
		}
	default:
		return botReply{text: "Usage: /sat report recipients [add|rm] ... or /sat report recipients to list"}
	}
}

// splitRecipientArgs splits the fields after the kind token into an optional
// item scope and the remaining target args. An item_id is recognized by its
// org- prefix (the changes collector's items are org ids); a leading ou_/oc_
// value is a target, so the scope is empty.
func splitRecipientArgs(fields []string, start int) (itemID string, rest []string) {
	rest = fields[start:]
	if len(rest) > 0 && strings.HasPrefix(rest[0], "org-") {
		itemID = rest[0]
		rest = rest[1:]
	}
	return itemID, rest
}

// reportRecipientsListReply lists the command-set recipients (item scope, kind,
// recipient, added_by, time). With none stored, delivery falls back to env /
// default.
func (s *server) reportRecipientsListReply() botReply {
	recs, err := s.store.ReportRecipients()
	if err != nil {
		return botReply{text: "Failed to list recipients: " + err.Error()}
	}
	if len(recs) == 0 {
		return botReply{text: "No command-set report recipients. Reports go as DM to the command-allowed users by default (SATURNUS_COMMAND_ALLOWED_USERS)."}
	}
	var b strings.Builder
	b.WriteString("📋 report 接收人（store）\n")
	for _, r := range recs {
		fmt.Fprintf(&b, "%s %s %s (added_by=%s %s)\n", itemScopeLabel(r.ItemID), r.Kind, r.Recipient,
			emptyOr(r.AddedBy, "?"), r.CreatedAt.Local().Format("2006-01-02 15:04:05"))
	}
	return botReply{text: strings.TrimSpace(b.String())}
}

// reportRecipientAddDM resolves the target (a @mention, bot/@all excluded,
// falling back to an explicit ou_ open_id) and stores it as a DM recipient,
// optionally scoped to an item. Adding the first dm recipient for an item
// takes over that item's DM delivery from the env/default fallback.
func (s *server) reportRecipientAddDM(fields []string, msg review.MessageContext) botReply {
	itemID, rest := splitRecipientArgs(fields, 5)
	openID, name := s.mentionedUser(msg)
	if openID == "" {
		if len(rest) < 1 || !strings.HasPrefix(rest[0], "ou_") {
			return botReply{text: "Usage: /sat report recipients add dm [item_id] <@user|ou_xxx>"}
		}
		openID = rest[0]
	}
	added, err := s.store.AddReportRecipient(itemID, "dm", openID, msg.SenderOpenID)
	if err != nil {
		return botReply{text: "Failed to add DM recipient: " + err.Error()}
	}
	if !added {
		return botReply{text: "DM recipient already present: " + scopePrefix(itemID) + openID}
	}
	label := openID
	if name != "" {
		label = name + " (" + openID + ")"
	}
	return botReply{text: "DM recipient added: " + scopePrefix(itemID) + label}
}

// reportRecipientAddChat stores a group recipient, optionally scoped to an
// item. An omitted chat_id is only valid inside a group (uses the current
// chat); an explicit chat_id different from the current chat is validated
// against the bot's memberships.
func (s *server) reportRecipientAddChat(fields []string, msg review.MessageContext) botReply {
	itemID, rest := splitRecipientArgs(fields, 5)
	chatID := ""
	if len(rest) >= 1 {
		chatID = rest[0]
	} else if msg.ChatType == "group" && msg.ChatID != "" {
		chatID = msg.ChatID
	}
	if chatID == "" {
		return botReply{text: "Usage: /sat report recipients add chat [item_id] [chat_id] (chat_id optional inside a group)"}
	}
	if msg.ChatID != chatID && s.lark.Enabled() {
		ch, err := s.lark.GetChat(chatID)
		if err != nil {
			return botReply{text: "Cannot find chat " + chatID + ": " + err.Error()}
		}
		if ch.IsKnownNonGroup() {
			return botReply{text: chatID + " is not a group chat (chat_mode=" + ch.ChatMode + ")."}
		}
	}
	added, err := s.store.AddReportRecipient(itemID, "chat", chatID, msg.SenderOpenID)
	if err != nil {
		return botReply{text: "Failed to add group recipient: " + err.Error()}
	}
	if !added {
		return botReply{text: "Group recipient already present: " + scopePrefix(itemID) + chatID}
	}
	name := chatID
	if ch, err := s.lark.GetChat(chatID); err == nil && ch.Name != "" {
		name = ch.Name
	}
	return botReply{text: "Group recipient added: " + scopePrefix(itemID) + name + " (" + chatID + ")"}
}

// reportRecipientRemoveFrom parses an optional item scope plus the target and
// removes the stored recipient. Removing the last dm recipient for an item
// restores the env/default DM fallback for that item; removing the last chat
// recipient disables group delivery for it again.
func (s *server) reportRecipientRemoveFrom(fields []string, msg review.MessageContext, kind string) botReply {
	itemID, rest := splitRecipientArgs(fields, 5)
	if len(rest) < 1 {
		return botReply{text: "Usage: /sat report recipients rm " + kind + " [item_id] <target>"}
	}
	return s.reportRecipientRemove(itemID, kind, rest[0])
}

// reportRecipientRemove deletes a stored recipient.
func (s *server) reportRecipientRemove(itemID, kind, recipient string) botReply {
	removed, err := s.store.RemoveReportRecipient(itemID, kind, recipient)
	if err != nil {
		return botReply{text: "Failed to remove " + kind + " recipient: " + err.Error()}
	}
	if !removed {
		return botReply{text: "No stored " + kind + " recipient: " + scopePrefix(itemID) + recipient}
	}
	return botReply{text: "Removed " + kind + " recipient: " + scopePrefix(itemID) + recipient}
}

// itemScopeLabel renders a recipient's item scope for listings.
func itemScopeLabel(itemID string) string {
	if itemID == "" {
		return "global"
	}
	return itemID
}

// scopePrefix renders "item <item_id> " for scoped recipients, "" for global.
func scopePrefix(itemID string) string {
	if itemID == "" {
		return ""
	}
	return "item " + itemID + " "
}

// emptyOr returns fallback when value is empty.
func emptyOr(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}
