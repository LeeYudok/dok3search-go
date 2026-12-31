// Command evidenceeval lets a local model answer with the MCP tools and
// compares max_tokens budgets (#53). Both servers must be on this machine.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type message struct {
	Role      string     `json:"role"`
	Content   string     `json:"content"`
	ToolCalls []toolCall `json:"tool_calls,omitempty"`
	ToolName  string     `json:"tool_name,omitempty"`
}

type toolCall struct {
	Function struct {
		Name      string                     `json:"name"`
		Arguments map[string]json.RawMessage `json:"arguments"`
	} `json:"function"`
}

type toolUse struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	Tokens    int    `json:"response_tokens"`
	Estimated int    `json:"estimated_tokens,omitempty"`
}

type result struct {
	ID          string    `json:"id"`
	Arm         int       `json:"max_tokens"` // 0: baseline
	Correct     bool      `json:"correct"`
	Cited       bool      `json:"cited"`
	InputTokens int       `json:"input_tokens"`
	Calls       []toolUse `json:"calls"`
	Seconds     float64   `json:"seconds"`
	Answer      string    `json:"answer"`
}

const system = `너는 제품 매뉴얼로 질문에 답한다. 반드시 kb_search로 근거를 찾고, 근거가 부족하면 kb_get_section으로 읽거나 다시 검색하라.
kb_search의 tags에는 질문에서 준 제품 태그를 넣고, query에는 짧은 영어 검색어를 넣어라.
기억으로 답하지 마라. 한국어로 세 줄 이내로 답하고, 마지막 줄에 "근거: <문서 경로>"를 적어라.`

const maxTurns = 8

var client = &http.Client{Timeout: 3 * time.Minute}

func main() {
	ollama := flag.String("ollama", "http://127.0.0.1:11434", "Ollama address")
	server := flag.String("url", "http://127.0.0.1:31790", "dok3search address")
	model := flag.String("model", "qwen3.8:27b", "model with tool support")
	file := flag.String("questions", "eval/evidence/questions.tsv", "question set")
	only := flag.String("ids", "", "comma-separated question ids; empty runs all")
	budgets := flag.String("budgets", "0,1000,2000,4000", "max_tokens values; 0 is the baseline")
	out := flag.String("out", "", "write raw results as JSON")
	flag.Parse()
	if err := run(*ollama, *server, *model, *file, *only, *budgets, *out); err != nil {
		fmt.Fprintln(os.Stderr, "evidenceeval:", err)
		os.Exit(1)
	}
}

func run(ollama, server, model, file, only, budgets, out string) error {
	raw, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	tools, err := toolSchemas(server)
	if err != nil {
		return err
	}
	var arms []int
	for _, b := range strings.Split(budgets, ",") {
		n, err := strconv.Atoi(b)
		if err != nil {
			return err
		}
		arms = append(arms, n)
	}
	var results []result
	for line := range strings.Lines(string(raw)) {
		f := strings.Split(strings.TrimRight(line, "\r\n"), "\t")
		if len(f) != 6 || f[0] == "# id" || only != "" && !strings.Contains(","+only+",", ","+f[0]+",") {
			continue
		}
		for _, arm := range arms {
			r, err := answer(ollama, server, model, tools, f, arm)
			if err != nil {
				return fmt.Errorf("question %s, budget %d: %w", f[0], arm, err)
			}
			results = append(results, r)
			fmt.Printf("q%s budget=%-4d correct=%-5v cited=%-5v input=%-6d calls=%d %.1fs\n", r.ID, r.Arm, r.Correct, r.Cited, r.InputTokens, len(r.Calls), r.Seconds)
		}
	}
	fmt.Println("\n| max_tokens | n | correct | cited | input tokens | tool calls | kb_search response mean / max | seconds |")
	fmt.Println("|---:|---:|---:|---:|---:|---:|---:|---:|")
	for _, arm := range arms {
		var n, correct, cited, input, calls, searches, sum, most int
		var secs float64
		for _, r := range results {
			if r.Arm != arm {
				continue
			}
			n++
			if r.Correct {
				correct++
			}
			if r.Cited {
				cited++
			}
			input += r.InputTokens
			calls += len(r.Calls)
			secs += r.Seconds
			for _, c := range r.Calls {
				if c.Name == "kb_search" {
					searches++
					sum += c.Tokens
					most = max(most, c.Tokens)
				}
			}
		}
		fmt.Printf("| %d | %d | %d | %d | %d | %d | %d / %d | %.0f |\n", arm, n, correct, cited, input, calls, sum/max(searches, 1), most, secs)
	}
	if out == "" {
		return nil
	}
	b, err := json.MarshalIndent(results, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(out, append(b, '\n'), 0o644)
}

func post[T any](url string, body T, token string, into *json.RawMessage) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(into); err != nil {
		return fmt.Errorf("%s: HTTP %s: %w", url, resp.Status, err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: HTTP %s: %s", url, resp.Status, *into)
	}
	return nil
}

type rpc struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int    `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

func callMCP(server, method string, params any) (json.RawMessage, error) {
	var raw json.RawMessage
	if err := post(server+"/mcp", rpc{"2.0", 1, method, params}, os.Getenv("MCP_KEY"), &raw); err != nil {
		return nil, err
	}
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	if len(env.Error) > 0 {
		return env.Error, nil // the model sees its own mistake, as in a real client
	}
	return env.Result, nil
}

// toolSchemas offers the same two tools in every arm. max_tokens is added by
// the harness, so the model never sees it.
func toolSchemas(server string) ([]map[string]any, error) {
	raw, err := callMCP(server, "tools/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	var list struct {
		Tools []struct {
			Name        string         `json:"name"`
			Description string         `json:"description"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	var out []map[string]any
	for _, t := range list.Tools {
		if t.Name != "kb_search" && t.Name != "kb_get_section" {
			continue
		}
		if props, ok := t.InputSchema["properties"].(map[string]any); ok {
			delete(props, "max_tokens")
		}
		out = append(out, map[string]any{"type": "function", "function": map[string]any{
			"name": t.Name, "description": t.Description, "parameters": t.InputSchema}})
	}
	if len(out) != 2 {
		return nil, fmt.Errorf("kb_search and kb_get_section not offered")
	}
	return out, nil
}

type options struct {
	Temperature float64 `json:"temperature"`
	Seed        int     `json:"seed"`
	NumCtx      int     `json:"num_ctx"`
	NumPredict  int     `json:"num_predict"`
}

func answer(ollama, server, model string, tools []map[string]any, f []string, arm int) (result, error) {
	r := result{ID: f[0], Arm: arm, Calls: []toolUse{}}
	msgs := []message{{Role: "system", Content: system}, {Role: "user", Content: "제품 태그: " + f[1] + "\n질문: " + f[3]}}
	start := time.Now()
	before, pending := 0, 0
	for range maxTurns {
		var raw json.RawMessage
		err := post(ollama+"/api/chat", map[string]any{"model": model, "messages": msgs, "tools": tools, "stream": false, "think": false,
			"options": options{0, 1, 40960, 700}}, "", &raw)
		if err != nil {
			return r, err
		}
		var resp struct {
			Message message `json:"message"`
			Prompt  int     `json:"prompt_eval_count"`
			Output  int     `json:"eval_count"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			return r, err
		}
		// The prompt grew by the last output and the tool response, so one
		// response is measured without a request that would evict the cache.
		if pending == 1 {
			r.Calls[len(r.Calls)-1].Tokens = resp.Prompt - before
		}
		before, pending = resp.Prompt+resp.Output, len(resp.Message.ToolCalls)
		if resp.Prompt == 0 {
			return r, fmt.Errorf("the model server did not report prompt tokens")
		}
		r.InputTokens += resp.Prompt
		msgs = append(msgs, resp.Message)
		if len(resp.Message.ToolCalls) == 0 {
			r.Answer = resp.Message.Content
			break
		}
		for _, c := range resp.Message.ToolCalls {
			args := c.Function.Arguments
			if args == nil {
				args = map[string]json.RawMessage{}
			}
			shown, _ := json.Marshal(args)
			if arm > 0 && c.Function.Name == "kb_search" {
				args["max_tokens"] = json.RawMessage(fmt.Sprint(arm))
			}
			got, err := callMCP(server, "tools/call", map[string]any{"name": c.Function.Name, "arguments": args})
			if err != nil {
				return r, err
			}
			text := string(got)
			var tool struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			}
			if json.Unmarshal(got, &tool) == nil && len(tool.Content) > 0 {
				text = tool.Content[0].Text
			}
			use := toolUse{Name: c.Function.Name, Arguments: string(shown)}
			var est struct {
				N int `json:"estimated_tokens"`
			}
			_ = json.Unmarshal([]byte(text), &est)
			use.Estimated = est.N
			if pending > 1 {
				if use.Tokens, err = countTokens(ollama, model, text); err != nil {
					return r, err
				}
			}
			r.Calls = append(r.Calls, use)
			msgs = append(msgs, message{Role: "tool", ToolName: c.Function.Name, Content: text})
		}
	}
	r.Seconds = time.Since(start).Seconds()
	r.Correct = r.Answer != ""
	for _, pattern := range strings.Split(f[4], " ;; ") {
		re, err := regexp.Compile(pattern)
		if err != nil {
			return r, err
		}
		r.Correct = r.Correct && re.MatchString(r.Answer)
	}
	for _, gold := range strings.Split(f[5], "|") {
		r.Cited = r.Cited || strings.Contains(r.Answer, gold)
	}
	return r, nil
}

// countTokens asks the model's own tokenizer.
func countTokens(ollama, model, text string) (int, error) {
	var raw json.RawMessage
	err := post(ollama+"/api/generate", map[string]any{"model": model, "prompt": text, "raw": true, "stream": false,
		"options": options{0, 1, 40960, 1}}, "", &raw)
	if err != nil {
		return 0, err
	}
	var resp struct {
		Prompt int `json:"prompt_eval_count"`
	}
	err = json.Unmarshal(raw, &resp)
	return resp.Prompt, err
}
