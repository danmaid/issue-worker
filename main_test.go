package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestExtractJSONContent_StripsCodeFence(t *testing.T) {
	input := "```json\n{\"action\":\"skip\"}\n```"
	got := extractJSONContent(input)
	if got != "{\"action\":\"skip\"}" {
		t.Fatalf("unexpected content: %q", got)
	}
}

func TestExtractJSONContent_RawJSON(t *testing.T) {
	input := " {\"action\":\"comment\"} "
	got := extractJSONContent(input)
	if got != "{\"action\":\"comment\"}" {
		t.Fatalf("unexpected content: %q", got)
	}
}

func TestDecisionUnmarshalCreatePR(t *testing.T) {
	payload := `{
  "action":"create_pr",
  "reason":"need fix",
  "content":"",
  "pr":{
    "branch":"feature/test",
    "commit_message":"fix: apply",
    "title":"Fix issue",
    "body":"detail",
    "patch":"diff --git a/main.go b/main.go",
    "summary":"created",
    "test_command":"go test ./..."
  }
}`

	var d Decision
	if err := json.Unmarshal([]byte(payload), &d); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}

	if d.Action != "create_pr" || d.PR == nil {
		t.Fatalf("unexpected action/pr: %+v", d)
	}
	if d.PR.Title != "Fix issue" {
		t.Fatalf("unexpected title: %s", d.PR.Title)
	}
}

func TestDefaultBranchName(t *testing.T) {
	name := defaultBranchName(12)
	if !strings.HasPrefix(name, "issue-12-") {
		t.Fatalf("unexpected branch name: %s", name)
	}
}
