package main

import (
	"fmt"
	"strings"

	"saturnus/internal/lark"
)

type satHelpCommand struct {
	command     string
	description string
}

type satHelpModule struct {
	name        string
	title       string
	color       string
	description string
	commands    []satHelpCommand
}

// satHelpModules defines the help directory and each module's commands.
// Keep it in sync with handleBotCommand and the README.
var satHelpModules = []satHelpModule{
	{name: "review", title: "PR 审阅", color: "orange", description: "发起审阅、查看问题并跟进处理", commands: []satHelpCommand{
		{"/sat reviews", "list recent PR reviews (archived reviews are hidden)"},
		{"/sat reviews all|archived", "list PR reviews including archived, or only archived"},
		{"/sat review <pr-url|review_id> [@user]", "start a review (optionally attribute the requester to @user), or show one review by id"},
		{"/sat retry <review_id>", "retry a failed review, or re-run after the PR head changed"},
		{"/sat clean-sessions <review_id|all>", "clean an archived review with a merged PR, including previously completed cleanups; all queues only new jobs"},
		{"/sat reset <review_id>", "reset the tool session and queue a fresh review context, even when the PR head is unchanged"},
		{"/sat post <review_id>", "publish the review's findings as GitHub inline comments (plus the verdict review); for reviews whose findings were never posted"},
		{"/sat refresh <review_id|all>", "sync PR and task state, archive merged/closed PRs and sync comments. Bulk refresh skips pending and running reviews"},
		{"/sat act <review_id> <instruction>", "resume the review session to act on the PR (e.g. inline comments for selected issues, concrete code for an issue)"},
		{"/sat threads <review_id>", "list all chat threads a review was requested in"},
		{"/sat describe review <review_id>", "show review details with finding counts"},
		{"/sat findings <review_id> [page]", "show findings with status and review round (5 per page)"},
		{"/sat notifications <review_id> [page]", "show requester result notifications and delivery status (one per page)"},
		{"/sat repos", "show the configured review repos"},
		{"/sat reply <review_id> <message>", "reviewer replies to the requester"},
		{"/sat requester <review_id> @user|ou_xxx", "update a review's requester (mention the user, or pass an open_id)"},
	}},
	{name: "github", title: "GitHub 映射", color: "blue", description: "将 GitHub 账号绑定到飞书用户，评审按 PR 作者自动归属请求人", commands: []satHelpCommand{
		{"/sat github bind <github_id> @user|ou_xxx", "bind a GitHub login to a Feishu user; reviews of that author's PRs are attributed to them"},
		{"/sat github bind @user|ou_xxx", "bind using the login read from the user's Feishu contact (Github ID custom field)"},
		{"/sat github sync", "scan all contact users and bind everyone with a Github ID value"},
		{"/sat github unbind <github_id>", "remove a GitHub → Feishu mapping"},
		{"/sat github list", "list all GitHub → Feishu mappings"},
	}},
	{name: "pr", title: "PR 与 CI", color: "green", description: "跟踪 PR，查看 CI 检查结果", commands: []satHelpCommand{
		{"/sat prs [refresh|all]", "list tracked PRs with CI and bypass counts; refresh discovers and polls all whitelisted PRs"},
		{"/sat pr <pr-url|owner/repo#number|pr_id>", "track/refresh a PR and show CI check details, including bypass policy"},
		{"/sat pr pause|resume <pr-url|owner/repo#number|pr_id>", "pause or resume local CI polling for one PR"},
		{"/sat describe pr <pr-url|owner/repo#number|pr_id>", "show a PR and its CI checks"},
	}},
	{name: "task", title: "任务", color: "blue", description: "管理任务及关联的 Issue、PR 和文档", commands: []satHelpCommand{
		{"/sat tasks", "list feature tasks (archived tasks are hidden)"},
		{"/sat tasks all|archived", "list tasks including archived, or only archived"},
		{"/sat task <task_id> [page]", "show task details and related items"},
		{"/sat task re-sync <task_id> [group_id]", "create or sync the linked Lark task"},
		{"/sat task link-lark <task_id> <lark_guid>", "link an existing Lark task"},
		{"/sat task reset-lark-create <task_id>", "reset an uncertain creation after checking Lark"},
		{"/sat task add-ref <task_id> <url> [title]", "attach a reference URL"},
		{"/sat task rm-ref <task_id> <ref_id>", "detach a reference URL"},
		{"/sat task create <issue-url>", "create a task from a GitHub issue"},
		{"/sat task create-title <title>", "create a task without an issue"},
		{"/sat task bind-issue <task_id> <issue-url>", "bind an issue to a task"},
		{"/sat task add-session <task_id> <tool> <session_id> [purpose]", "link a tool session"},
		{"/sat task rm-session <task_id> <link_id>", "unlink a tool session"},
		{"/sat task add-doc <task_id> <owner/repo:path>", "attach a local design doc to a task"},
		{"/sat task rm-doc <task_id> <doc_id>", "detach a design doc"},
		{"/sat task add-pr <task_id> <pr-url>", "attach a PR and snapshot its review/Feishu-task state"},
		{"/sat task rm-pr <task_id> <pr_id>", "detach a PR"},
		{"/sat task refresh <task_id|all>", "re-sync issue/PR/review/Feishu-task state"},
		{"/sat task close <task_id>", "archive a task"},
	}},
	{name: "session", title: "会话与审批", color: "purple", description: "查看工具会话，处理审批请求", commands: []satHelpCommand{
		{"/sat sessions", "list recent sessions"},
		{"/sat pending", "list pending approvals"},
		{"/sat session <session_id>", "show one session"},
		{"/sat approve <request_id>", "approve a pending request"},
		{"/sat deny <request_id> <reason>", "deny a pending request"},
		{"/sat autopass on|off <session_id>", "toggle auto-approve for a session"},
	}},
	{name: "report", title: "变更报告", color: "turquoise", description: "查看实例变更，配置监控项和接收人", commands: []satHelpCommand{
		{"/sat report", "run one manual report pass now and reply with a summary"},
		{"/sat report status", "show module switch, interval, collectors, items, recipients, and watermarks"},
		{"/sat report item", "list command-set collector items"},
		{"/sat report item add <collector> <item_id> [--ops-token-env NAME] [--ops-token VALUE] [--ops-base URL]", "add an item for a collector (for changes the item_id is an org id); token as env var reference or literal, never echoed"},
		{"/sat report item rm <collector> <item_id>", "remove an item"},
		{"/sat report preview <collector> <item_id> --since <RFC3339> [--until <RFC3339>]", "collect one item over an explicit window and render the report to this chat (read-only: no send, no watermark/dedup change)"},
		{"/sat report skip", "list per-collector action skip rules (those actions are dropped from reports)"},
		{"/sat report skip add <collector> <action>", "skip events of one action type (exact match) for every item of a collector"},
		{"/sat report skip rm <collector> <action>", "remove a skip rule"},
		{"/sat report recipients", "list command-set recipients (dm + chat)"},
		{"/sat report recipients add dm [item_id] <@user|ou_xxx>", "add a DM recipient (mention the user, or pass an open_id); item_id scopes it to one item"},
		{"/sat report recipients add chat [item_id] [chat_id]", "add a group recipient (chat_id optional inside a group); item_id scopes it to one item"},
		{"/sat report recipients rm dm [item_id] <ou_xxx>", "remove a DM recipient"},
		{"/sat report recipients rm chat [item_id] <chat_id>", "remove a group recipient"},
	}},
	{name: "admin", title: "群组与用户", color: "grey", description: "设置群组模式，查询用户信息", commands: []satHelpCommand{
		{"/sat groups", "list groups the bot has joined and their modes"},
		{"/sat group [chat_id]", "show a group's mode (defaults to the current group)"},
		{"/sat group mode <flags> [chat_id]", "set a group's mode flags (review, report, or report|review); omit chat_id when running inside the group"},
		{"/sat whoami", "show your open_id"},
		{"/sat whois <name|email|mobile>", "resolve a user to open_id"},
	}},
}

func helpReply(args []string) botReply {
	var text strings.Builder
	if len(args) == 1 {
		for _, module := range satHelpModules {
			if module.name != args[0] {
				continue
			}
			rows := make([]map[string]any, 0, len(module.commands))
			for _, command := range module.commands {
				fmt.Fprintf(&text, "%s - %s\n", command.command, command.description)
				rows = append(rows, map[string]any{"command": command.command, "description": command.description})
			}
			text.WriteString("\nUse /sat help to view all modules.")
			// Plain text preserves literal placeholders and optional arguments.
			table := summaryTable("Saturnus · "+module.title, rows,
				lark.TableColumn{Name: "command", Display: "命令", DataType: lark.ColumnText, Width: "45%"},
				lark.TableColumn{Name: "description", Display: "说明", DataType: lark.ColumnText, Width: "55%"},
			)
			table.Description = "输入 **/sat help** 查看全部模块。"
			return botReply{text: text.String(), table: table}
		}
		fmt.Fprintf(&text, "Unknown help module %q.\n\n", args[0])
	} else if len(args) > 1 {
		text.WriteString("Usage: /sat help [module]\n\n")
	}

	description := "输入下方命令查看对应模块的用法。"
	if text.Len() > 0 {
		description = summaryText(text.String(), 128) + "\n" + description
	}
	rows := make([]map[string]any, 0, len(satHelpModules))
	for _, module := range satHelpModules {
		command := "/sat help " + module.name
		fmt.Fprintf(&text, "%s - %s\n", command, module.description)
		rows = append(rows, map[string]any{
			"module":      lark.OptionTag(module.title, module.color),
			"command":     command,
			"description": module.description,
		})
	}
	text.WriteString("\nUse /sat help <module> to view commands.")
	table := summaryTable("Saturnus · 命令目录", rows,
		lark.TableColumn{Name: "module", Display: "模块", DataType: lark.ColumnOption, Width: "20%"},
		lark.TableColumn{Name: "command", Display: "帮助命令", DataType: lark.ColumnText, Width: "30%"},
		lark.TableColumn{Name: "description", Display: "功能", DataType: lark.ColumnText, Width: "50%"},
	)
	table.PageSize = len(rows) // Keep the short module directory on one page.
	table.Description = description
	return botReply{text: text.String(), table: table}
}
