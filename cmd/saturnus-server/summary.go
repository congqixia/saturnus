package main

import (
	"fmt"
	"strings"
	"time"

	"saturnus/internal/lark"
	"saturnus/internal/prs"
	"saturnus/internal/review"
	"saturnus/internal/store"
)

// Cap the records shared by the summary card and its text fallback before pagination.
const summaryRowLimit = 30

func summaryTable(title string, rows []map[string]any, columns ...lark.TableColumn) *lark.TableCard {
	return &lark.TableCard{Title: title, PageSize: 5, AutoHeight: true, Columns: columns, Rows: rows}
}

// Titles come from GitHub or chat. Keep them on one line and prevent embedded
// Lark tags (including mentions) from being interpreted inside the grey text.
func summaryText(value string, limit int) string {
	value = strings.Join(strings.Fields(value), " ")
	return strings.NewReplacer("<", "＜", ">", "＞", "~", "～").Replace(taskDetailText(value, limit))
}

func withSummaryTitle(primary, title string) string {
	title = summaryText(title, 120)
	if title == "" {
		return primary
	}
	return primary + "\n<font color=grey>" + title + "</font>"
}

func summaryPR(repo string, number int) string {
	label := fmt.Sprintf("%s#%d", repo, number)
	if !prs.ValidRepo(repo) || number <= 0 {
		return summaryText(label, 150)
	}
	return taskDetailLink(label, fmt.Sprintf("https://github.com/%s/pull/%d", repo, number))
}

func reviewSummary(req store.ReviewRequest) string {
	primary := summaryPR(req.Repo, req.PRNumber)
	if verdict := review.VerdictAbbreviation(req.Verdict); verdict != "" {
		primary += " · **" + verdict + "**"
	}
	if review.ReviewOutdated(req) {
		primary += " · **OUTDATED**"
	}
	return withSummaryTitle(primary+"\n"+summaryText(req.ID, 100), req.Title)
}

// All rows in a reply use one snapshot of the server's local time.
func summaryTime(t, now time.Time, ago bool) string {
	if t.IsZero() {
		return "—"
	}
	t = t.In(now.Location())
	layout := "15:04"
	if t.Year() != now.Year() {
		layout = "2006-01-02 15:04"
	} else if t.YearDay() != now.YearDay() {
		layout = "01-02 15:04"
	}
	stamp := t.Format(layout)
	if t.After(now) {
		return stamp
	}
	minutes := int(now.Sub(t) / time.Minute)
	var age string
	switch {
	case minutes >= 24*60:
		age = fmt.Sprintf("%dd%dh", minutes/(24*60), minutes/60%24)
	case minutes >= 60:
		age = fmt.Sprintf("%dh%dm", minutes/60, minutes%60)
	default:
		age = fmt.Sprintf("%dm", minutes)
	}
	if ago {
		age += "前"
	}
	return stamp + " <font color=grey>(" + age + ")</font>"
}

func summaryTitle(title string, total, shown int) string {
	if total > shown {
		return fmt.Sprintf("%s（显示 %d / %d 条）", title, shown, total)
	}
	return title
}

func draftOption(draft bool) any {
	if draft {
		return lark.OptionTag("草稿", "grey")
	}
	return lark.OptionTag("开放中", "blue")
}
