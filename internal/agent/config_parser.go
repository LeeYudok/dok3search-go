package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type configParsers struct{ jq, yq string }

func configuredParsers() configParsers {
	return configParsers{os.Getenv("DOK3_JQ_PATH"), os.Getenv("DOK3_YQ_PATH")}
}
func (p configParsers) configured() bool { return p.jq != "" || p.yq != "" }
func executable(file string) bool {
	if !filepath.IsAbs(file) {
		return false
	}
	_, err := exec.LookPath(file)
	return err == nil
}
func (p configParsers) available() bool { return executable(p.jq) || executable(p.yq) }

const configLimit = 1 << 20

// configTimeout bounds one parser run. Tests of the parsed values raise it.
var configTimeout = 2 * time.Second

type configOutput struct {
	buf      bytes.Buffer
	overflow bool
}

func (w *configOutput) Write(b []byte) (int, error) {
	if len(b) > configLimit-w.buf.Len() {
		w.overflow = true
		return 0, io.ErrShortWrite
	}
	return w.buf.Write(b)
}

// Only a constant identity filter runs in the child. Keys stay in Go so even
// expression-like keys are literal data and cannot invoke parser operations.
func (p configParsers) extract(ext, body string, segments []json.RawMessage) configResult {
	var file string
	var args []string
	switch strings.ToLower(ext) {
	case ".json":
		file = p.jq
		args = []string{"-L", ".", "-c", "."}
	case ".yaml", ".yml":
		file = p.yq
		args = []string{"eval", "--header-preprocess=false", "--security-disable-env-ops", "--security-disable-file-ops", "--expression", ".", "-p", "yaml", "-o", "json", "-I", "0", "-"}
	default:
		return configResult{Status: "unsupported_format"}
	}
	if !executable(file) {
		return configResult{Status: "tool_missing"}
	}
	if len(body) > configLimit {
		return configResult{Status: "input_limit"}
	}
	if strings.EqualFold(ext, ".json") && !json.Valid([]byte(body)) {
		return configResult{Status: "parse_error"}
	}
	data, status := runParser(file, args, body, configTimeout)
	if status != "" {
		return configResult{Status: status}
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	var root, extra json.RawMessage
	if dec.Decode(&root) != nil {
		return configResult{Status: "parse_error"}
	}
	if err := dec.Decode(&extra); err == nil {
		return configResult{Status: "multiple_documents"}
	} else if err != io.EOF {
		return configResult{Status: "parse_error"}
	}
	return configLookup(root, segments)
}

func runParser(file string, args []string, body string, timeout time.Duration) ([]byte, string) {
	// jq can auto-load ~/.jq. Isolate both HOME and the module search path.
	dir, err := os.MkdirTemp("", "config-")
	if err != nil {
		return nil, "tool_error"
	}
	defer os.RemoveAll(dir)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, file, args...)
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir}
	cmd.WaitDelay = 100 * time.Millisecond
	cmd.Stdin = strings.NewReader(body)
	var out configOutput
	cmd.Stdout = &out
	err = cmd.Run()
	switch {
	case ctx.Err() != nil:
		return nil, "timeout"
	case out.overflow:
		return nil, "output_limit"
	case os.IsNotExist(err):
		return nil, "tool_missing"
	case err != nil && cmd.ProcessState == nil:
		return nil, "tool_error"
	case err != nil:
		return nil, "parse_error"
	}
	return out.buf.Bytes(), ""
}
