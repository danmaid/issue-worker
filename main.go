package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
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

func main() {
	token := os.Getenv("GITHUB_TOKEN")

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

		result := askQwen(context)

		// 結果を表示
		fmt.Printf(
			"\n========== Issue #%d ==========\n%s\n",
			issue.Number,
			result,
		)

		fmt.Println("================================")
		fmt.Println()
	}

	fmt.Println("Done.")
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

	resp, _ := http.DefaultClient.Do(req)
	defer resp.Body.Close()

	var issues []Issue
	json.NewDecoder(resp.Body).Decode(&issues)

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

	resp, _ := http.DefaultClient.Do(req)
	defer resp.Body.Close()

	var comments []Comment
	json.NewDecoder(resp.Body).Decode(&comments)

	return comments
}

// Qwen に問い合わせ
func askQwen(input string) string {
	payload := map[string]any{
		"model": llmModel,
		"messages": []map[string]string{
			{
				"role": "system",
				"content": `
あなたは GitHub Issue を通じて仕事を進める AI Worker です。

Issue の内容とコメントを確認し、
依頼された仕事を理解してください。

現在の状況を分析し、
次に何をすべきか判断してください。

必要なら質問、調査結果、進捗などを回答してください。
`,
			},
			{
				"role":    "user",
				"content": input,
			},
		},
		"stream": false,
	}

	data, _ := json.Marshal(payload)

	resp, _ := http.Post(
		llmURL,
		"application/json",
		bytes.NewReader(data),
	)
	defer resp.Body.Close()

	var result struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}

	json.NewDecoder(resp.Body).Decode(&result)

	return result.Choices[0].Message.Content
}
