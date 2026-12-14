package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "buildcheck failed: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("buildcheck: ALL CHECKS PASSED")
}

func run() error {
	env := append(os.Environ(),
		"GOTOOLCHAIN=local",
		"GOPROXY=off",
		"GOSUMDB=off",
	)

	// 1. gofmt check
	fmt.Println("[1/7] gofmt check")
	out, err := runCmd(env, "gofmt", "-l", ".")
	if err != nil {
		return fmt.Errorf("gofmt: %w", err)
	}
	if strings.TrimSpace(out) != "" {
		return fmt.Errorf("unformatted files:\n%s", out)
	}

	// 2. go.mod zero-require check
	fmt.Println("[2/7] go.mod zero-require check")
	modBytes, err := os.ReadFile("go.mod")
	if err != nil {
		return fmt.Errorf("read go.mod: %w", err)
	}
	for _, line := range strings.Split(string(modBytes), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "require") {
			return fmt.Errorf("go.mod must have zero require directives, found: %s", trimmed)
		}
	}

	// 3. go vet
	fmt.Println("[3/7] go vet ./...")
	if _, err := runCmd(env, "go", "vet", "./..."); err != nil {
		return fmt.Errorf("go vet: %w", err)
	}

	// 4. CGO_ENABLED=0 native build
	fmt.Println("[4/7] CGO_ENABLED=0 go build ./...")
	cgoOff := append(append([]string(nil), env...), "CGO_ENABLED=0")
	if _, err := runCmd(cgoOff, "go", "build", "./..."); err != nil {
		return fmt.Errorf("go build: %w", err)
	}

	// 5. Windows amd64 cross-compile check
	fmt.Println("[5/7] GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./cmd/dok3search")
	tmpDir, err := os.MkdirTemp("", "dok3search-win-build-*")
	if err != nil {
		return fmt.Errorf("mkdirtemp: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	winEnv := append(append([]string(nil), cgoOff...), "GOOS=windows", "GOARCH=amd64")
	winOut := filepath.Join(tmpDir, "dok3search.exe")
	if _, err := runCmd(winEnv, "go", "build", "-o", winOut, "./cmd/dok3search"); err != nil {
		return fmt.Errorf("windows cross-compile: %w", err)
	}

	// 6. go test (-race when supported; pure CGO_ENABLED=0 fallback on air-gap Windows without gcc)
	useRace := runtime.GOOS != "windows"
	if !useRace {
		if _, err := exec.LookPath("gcc"); err == nil {
			useRace = true
		}
	}
	if useRace {
		fmt.Println("[6/7] go test -race ./...")
		if _, err := runCmd(env, "go", "test", "-race", "./..."); err != nil {
			return fmt.Errorf("go test -race: %w", err)
		}
	} else {
		fmt.Println("[6/7] CGO_ENABLED=0 go test ./... (gcc not found on Windows; skipping -race)")
		if _, err := runCmd(cgoOff, "go", "test", "./..."); err != nil {
			return fmt.Errorf("go test: %w", err)
		}
	}

	// 7. AST rulecheck
	fmt.Println("[7/7] go run ./scripts/go/rulecheck")
	if _, err := runCmd(env, "go", "run", "./scripts/go/rulecheck"); err != nil {
		return fmt.Errorf("rulecheck: %w", err)
	}

	return nil
}

func runCmd(env []string, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Env = env
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Run(); err != nil {
		return buf.String(), fmt.Errorf("%s %s: %w\n%s", name, strings.Join(args, " "), err, buf.String())
	}
	return buf.String(), nil
}
