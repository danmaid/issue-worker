package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	githubOwner = "danmaid"
	githubRepo  = "issue-worker"

	githubAPI = "https://api.github.com"

	llmURL   = "http://192.168.1.210:8080/v1/chat/completions"
	llmModel = "/models/Qwen3-30B-A3B-Q6_K.gguf"
)

type Issue struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	Body   string `json:"body"`
	State  string `json:"state"`

	PullRequest *struct {
		URL string `json:"url"`
	} `json:"pull_request"`
}

type Comment struct {
	User struct {
		Login string `json:"login"`
	} `json:"user"`

	Body string `json:"body"`
}

type Decision struct {
	Action  string        `json:"action"`
	Reason  string        `json:"reason"`
	Content string        `json:"content"`
	PR      *PRDefinition `json:"pr,omitempty"`
}

type PRDefinition struct {
	Branch        string `json:"branch"`
	CommitMessage string `json:"commit_message"`
	Title         string `json:"title"`
	Body          string `json:"body"`
	Patch         string `json:"patch"`
	Summary       string `json:"summary"`
	TestCommand   string `json:"test_command"`
}

func main() {
	token := os.Getenv("GITHUB_TOKEN")
	if token == "" {
		fmt.Println("GITHUB_TOKEN is required")
		os.Exit(1)
	}

	// GitHub から Open Issue を取得
	fmt.Println("Fetching GitHub Issues...")

	issues := getIssues(token)

	fmt.Printf("Found %d issues\n\n", len(issues))

	// Issue ごとに仕事を処理
	for _, issue := range issues {
		fmt.Printf("Processing Issue #%d: %s\n",
			issue.Number, issue.Title)

		// コメントを取得
		comments := getComments(token, issue.Number)

		// LLM に渡すコンテキストを構築
		context := fmt.Sprintf(
			"# Issue #%d\n\nTitle: %s\n\nDescription:\n%s\n\n# Comments\n",
			issue.Number,
			issue.Title,
			issue.Body,
		)

		for _, comment := range comments {
			context += fmt.Sprintf(
				"\n## %s\n%s\n",
				comment.User.Login,
				comment.Body,
			)
		}

		// Qwen に問い合わせ
		fmt.Println("Calling Qwen...")

		decision, err := askQwen(context)
		if err != nil {
			fmt.Println("Failed to parse decision:", err)
			continue
		}

		fmt.Println("Reason:", decision.Reason)

		switch decision.Action {
		case "skip":
			fmt.Println("No action required.")
		case "comment":
			if decision.Content == "" {
				fmt.Println("Comment action selected but content is empty. Skipped.")
				continue
			}

			fmt.Printf(
				"\n========== Issue #%d ==========%s\n",
				issue.Number,
				"",
			)
			fmt.Println(decision.Content)

			if err := postComment(token, issue.Number, decision.Content); err != nil {
				fmt.Println("Failed to post comment:", err)
				continue
			}

			fmt.Println("Comment posted to GitHub.")
			fmt.Println("================================")
		case "create_pr":
			if err := createPRFlow(token, issue, decision); err != nil {
				fmt.Println("Failed to create PR flow:", err)
				continue
			}
		default:
			fmt.Printf("Unknown action %q. Skipped.\n", decision.Action)
		}

		fmt.Println()
	}

	fmt.Println("Done.")
}

func createPRFlow(token string, issue Issue, decision Decision) error {
	if decision.PR == nil {
		return errors.New("action=create_pr requires pr object")
	}

	pr := decision.PR
	if pr.Title == "" || pr.Patch == "" {
		return errors.New("pr.title and pr.patch are required")
	}

	branch := pr.Branch
	if branch == "" {
		branch = defaultBranchName(issue.Number)
	}

	if _, err := runGitCommand("checkout", "-b", branch); err != nil {
		return fmt.Errorf("create branch: %w", err)
	}

	patchPath := filepath.Join(os.TempDir(), fmt.Sprintf("issue-%d.patch", issue.Number))
	if err := os.WriteFile(patchPath, []byte(pr.Patch), 0o600); err != nil {
		return fmt.Errorf("write patch: %w", err)
	}

	if _, err := runGitCommand("apply", patchPath); err != nil {
		return fmt.Errorf("apply patch: %w", err)
	}

	if _, err := runGitCommand("add", "-A"); err != nil {
		return fmt.Errorf("git add: %w", err)
	}

	status, err := runGitCommand("status", "--porcelain")
	if err != nil {
		return fmt.Errorf("git status: %w", err)
	}
	if strings.TrimSpace(status) == "" {
		return errors.New("patch did not produce any file changes")
	}

	testCommand := pr.TestCommand
	if testCommand == "" {
		testCommand = os.Getenv("TEST_COMMAND")
	}
	if testCommand == "" {
		testCommand = "GO111MODULE=off go test"
	}

	if _, err := runShell(testCommand); err != nil {
		_, _ = runGitCommand("reset", "--hard")
		return fmt.Errorf("test command failed (%s): %w", testCommand, err)
	}

	commitMessage := pr.CommitMessage
	if commitMessage == "" {
		commitMessage = fmt.Sprintf("Issue #%d automated fix", issue.Number)
	}

	if _, err := runGitCommand("commit", "-m", commitMessage); err != nil {
		return fmt.Errorf("git commit: %w", err)
	}

	if _, err := runGitCommand("push", "-u", "origin", branch); err != nil {
		return fmt.Errorf("git push: %w", err)
	}

	base := os.Getenv("GITHUB_BASE_BRANCH")
	if base == "" {
		base = "main"
	}

	prURL, err := createPullRequest(token, pr.Title, pr.Body, branch, base)
	if err != nil {
		return fmt.Errorf("create pull request: %w", err)
	}

	summary := pr.Summary
	if summary == "" {
		summary = fmt.Sprintf("PR を作成しました: %s", prURL)
	}

	if err := postComment(token, issue.Number, summary); err != nil {
		return fmt.Errorf("post summary comment: %w", err)
	}

	fmt.Println("PR created:", prURL)
	return nil
}

func createPullRequest(token, title, body, head, base string) (string, error) {
	url := fmt.Sprintf("%s/repos/%s/%s/pulls", githubAPI, githubOwner, githubRepo)

	payload := map[string]string{
		"title": title,
		"body":  body,
		"head":  fmt.Sprintf("%s:%s", githubOwner, head),
		"base":  base,
	}

	data, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	req, err := http.NewRequest("POST", url, bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("github api returned %s", resp.Status)
	}

	var result struct {
		HTMLURL string `json:"html_url"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", err
	}
	if result.HTMLURL == "" {
		return "", errors.New("pull request url is empty")
	}

	return result.HTMLURL, nil
}

func defaultBranchName(issueNumber int) string {
	return fmt.Sprintf("issue-%d-%d", issueNumber, time.Now().Unix())
}

func runGitCommand(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}
	return string(output), nil
}

func runShell(command string) (string, error) {
	cmd := exec.Command("bash", "-lc", command)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("shell command failed: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return string(output), nil
}

// GitHub Issues を取得
func getIssues(token string) []Issue {
	url := fmt.Sprintf(
		"%s/repos/%s/%s/issues?state=open&per_page=100",
		githubAPI,
		githubOwner,
		githubRepo,
	)

	req, _ := http.NewRequest("GET", url, nil)

	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Println("Failed to fetch issues:", err)
		return nil
	}
	defer resp.Body.Close()

	var issues []Issue
	if err := json.NewDecoder(resp.Body).Decode(&issues); err != nil {
		fmt.Println("Failed to decode issues:", err)
		return nil
	}

	// Pull Request は除外
	filtered := []Issue{}

	for _, issue := range issues {
		if issue.PullRequest == nil {
			filtered = append(filtered, issue)
		}
	}

	return filtered
}

// Issue Comments を取得
func getComments(token string, number int) []Comment {
	url := fmt.Sprintf(
		"%s/repos/%s/%s/issues/%d/comments?per_page=100",
		githubAPI,
		githubOwner,
		githubRepo,
		number,
	)

	req, _ := http.NewRequest("GET", url, nil)

	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Println("Failed to fetch comments:", err)
		return nil
	}
	defer resp.Body.Close()

	var comments []Comment
	if err := json.NewDecoder(resp.Body).Decode(&comments); err != nil {
		fmt.Println("Failed to decode comments:", err)
		return nil
	}

	return comments
}

// Qwen に問い合わせ
func askQwen(input string) (Decision, error) {
	payload := map[string]any{
		"model": llmModel,
		"messages": []map[string]string{
			{
				"role": "system",
				"content": `
あなたは GitHub Issue を通じて仕事を進める AI Worker です。

Issue の本文とすべてのコメントを確認し、
現在の状況を総合的に判断してください。

あなた自身の過去のコメントも確認してください。

必要ならコメントだけでなく PR 作成まで実行できる情報を返してください。

以下の JSON 形式で必ず回答してください。

{
  "action": "comment" | "create_pr" | "skip",
  "reason": "判断理由",
  "content": "comment のときに投稿するコメント。不要なら空文字",
  "pr": {
    "branch": "作成するブランチ名（空なら自動生成）",
    "commit_message": "コミットメッセージ",
    "title": "PRタイトル",
    "body": "PR本文",
    "patch": "git apply 可能な unified diff",
    "summary": "PR作成後に issue へ投稿する要約コメント",
    "test_command": "変更整合性確認のために実行するコマンド（省略可）"
  }
}

- action が create_pr の場合は pr.title と pr.patch を必須で埋めてください。
- 変更整合性確認のため、test_command にはテスト実行コマンドを含めてください（不明なら空で可）。
- action が skip の場合、content と pr は空にしてください。
`,
			},
			{
				"role":    "user",
				"content": input,
			},
		},
		"stream": false,
	}

	data, err := json.Marshal(payload)
	if err != nil {
		return Decision{}, err
	}

	resp, err := http.Post(
		llmURL,
		"application/json",
		bytes.NewReader(data),
	)
	if err != nil {
		return Decision{}, err
	}
	defer resp.Body.Close()

	var result struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return Decision{}, err
	}
	if len(result.Choices) == 0 {
		return Decision{}, errors.New("llm response has no choices")
	}

	var decision Decision
	content := extractJSONContent(result.Choices[0].Message.Content)
	if err := json.Unmarshal([]byte(content), &decision); err != nil {
		return Decision{}, err
	}
	return decision, nil
}

func extractJSONContent(content string) string {
	trimmed := strings.TrimSpace(content)
	if strings.HasPrefix(trimmed, "```") {
		trimmed = strings.TrimPrefix(trimmed, "```json")
		trimmed = strings.TrimPrefix(trimmed, "```")
		trimmed = strings.TrimSuffix(trimmed, "```")
	}
	return strings.TrimSpace(trimmed)
}

// GitHub Issue にコメントを投稿
func postComment(token string, number int, body string) error {
	url := fmt.Sprintf(
		"%s/repos/%s/%s/issues/%d/comments",
		githubAPI,
		githubOwner,
		githubRepo,
		number,
	)

	payload := map[string]string{
		"body": body,
	}

	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	req, err := http.NewRequest(
		"POST",
		url,
		bytes.NewReader(data),
	)
	if err != nil {
		return err
	}

	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		return fmt.Errorf("github api returned %s", resp.Status)
	}

	return nil
}
