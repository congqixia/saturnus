package main

import (
	"strings"
	"testing"

	"saturnus/internal/lark"
	"saturnus/internal/review"
)

func TestHelpDirectory(t *testing.T) {
	srv := &server{}
	for _, command := range []string{"/sat", "/sat help"} {
		reply := srv.handleBotCommand(command, review.MessageContext{})
		checkDirectory(t, reply)
	}
}

func checkDirectory(t *testing.T, reply botReply) {
	t.Helper()
	table := reply.table
	if table == nil || table.Title != "Saturnus · 命令目录" || len(table.Rows) != len(satHelpModules) || table.PageSize != len(table.Rows) {
		t.Fatalf("missing single-page directory: %+v", table)
	}
	if len(table.Columns) != 3 || table.Columns[0].DataType != lark.ColumnOption || strings.Contains(reply.text, "/sat review <") || strings.Contains(reply.text, "/sat task add-") || len(reply.text) > 1000 {
		t.Fatalf("expected a short module directory: %+v", reply)
	}
	for i, module := range satHelpModules {
		row := table.Rows[i]
		tag := row["module"].(map[string]any)
		command := "/sat help " + module.name
		if tag["text"] != module.title || tag["color"] != module.color || row["command"] != command || row["description"] != module.description || !strings.Contains(reply.text, command) {
			t.Errorf("directory missing module %s: %+v", module.name, row)
		}
	}
}

func TestHelpModules(t *testing.T) {
	srv := &server{}
	for _, tc := range []struct {
		module  string
		command string
	}{
		{"review", "/sat review <pr-url|review_id> [@user]"},
		{"pr", "/sat prs [refresh|all]"},
		{"task", "/sat task create <issue-url>"},
		{"session", "/sat approve <request_id>"},
		{"report", "/sat report item add <collector> <item_id> [--ops-token-env NAME] [--ops-token VALUE] [--ops-base URL]"},
		{"admin", "/sat group [chat_id]"},
	} {
		t.Run(tc.module, func(t *testing.T) {
			reply := srv.handleBotCommand("/sat help "+tc.module, review.MessageContext{})
			table := reply.table
			if table == nil || table.PageSize != 5 || !table.AutoHeight || !strings.Contains(reply.text, tc.command) || table.Columns[0].DataType != lark.ColumnText {
				t.Fatalf("missing module commands: %+v", reply)
			}
			for _, module := range satHelpModules {
				if module.name == tc.module && len(table.Rows) != len(module.commands) {
					t.Fatalf("unexpected command count: %d", len(table.Rows))
				}
				for i, command := range module.commands {
					line := command.command + " - " + command.description + "\n"
					want := 0
					if module.name == tc.module {
						want = 1
						if row := table.Rows[i]; row["command"] != command.command || row["description"] != command.description {
							t.Errorf("incorrect command row: %+v", row)
						}
					}
					if strings.Count(reply.text, line) != want {
						t.Errorf("%s: command %q should appear %d times", tc.module, command.command, want)
					}
				}
			}
			if !strings.Contains(reply.text, "/sat help to view all modules") || !strings.Contains(table.Description, "/sat help") {
				t.Error("missing link back to module directory")
			}
		})
	}
}

func TestHelpInvalidModule(t *testing.T) {
	srv := &server{}
	for _, tc := range []struct {
		command string
		want    string
	}{
		{"/sat help missing", `Unknown help module "missing".`},
		{"/sat help review extra", "Usage: /sat help [module]"},
	} {
		reply := srv.handleBotCommand(tc.command, review.MessageContext{})
		checkDirectory(t, reply)
		for _, output := range []struct{ text, want string }{
			{reply.text, tc.want},
			{reply.table.Description, escapeMarkdown(tc.want)},
		} {
			if !strings.Contains(output.text, output.want) {
				t.Errorf("%s: expected error and module directory: %s", tc.command, output.text)
			}
		}
	}
}
