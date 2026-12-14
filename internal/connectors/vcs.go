package connectors

import (
	"bytes"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// CommandOutput captures stdout, stderr, and exit code from an external CLI command.
type CommandOutput struct {
	Stdout   []byte
	Stderr   string
	ExitCode int
}

// CommandRunner abstracts process execution for deterministic VCS & CLI testing.
type CommandRunner interface {
	Run(program string, args []string, cwd string) (CommandOutput, error)
}

// StdCommandRunner executes commands via os/exec.
type StdCommandRunner struct{}

// Run executes program with args in cwd.
func (StdCommandRunner) Run(program string, args []string, cwd string) (CommandOutput, error) {
	cmd := exec.Command(program, args...)
	if cwd != "" {
		cmd.Dir = cwd
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			code = exitErr.ExitCode()
		} else {
			return CommandOutput{}, err
		}
	}
	return CommandOutput{
		Stdout:   stdout.Bytes(),
		Stderr:   stderr.String(),
		ExitCode: code,
	}, nil
}

// ScannedVCSFile holds one file retrieved from Git or SVN.
type ScannedVCSFile struct {
	RelativePath string
	Bytes        []byte
}

// VCSBatch is the incremental output of GitRepoConnector or SvnConnector.
type VCSBatch struct {
	Revision   string
	Files      []ScannedVCSFile
	DeletedIDs []string
	Skipped    []string
}

// GitRepoConnector performs full and incremental diff-tree collection over a local Git repo.
type GitRepoConnector struct {
	sourceID string
	rootDir  string
	runner   CommandRunner
}

// NewGitRepoConnector creates a Git connector for rootDir.
func NewGitRepoConnector(sourceID, rootDir string, runner CommandRunner) *GitRepoConnector {
	if runner == nil {
		runner = StdCommandRunner{}
	}
	return &GitRepoConnector{sourceID: sourceID, rootDir: rootDir, runner: runner}
}

// HeadRevision returns the current HEAD commit hash.
func (g *GitRepoConnector) HeadRevision() (string, error) {
	out, err := g.runner.Run("git", []string{"rev-parse", "HEAD"}, g.rootDir)
	if err != nil {
		return "", domain.WrapError(domain.ErrKindStorage, "git rev-parse HEAD", err)
	}
	if out.ExitCode != 0 {
		return "", domain.NewError(domain.ErrKindStorage, "git rev-parse HEAD failed: "+strings.TrimSpace(out.Stderr))
	}
	return strings.TrimSpace(string(out.Stdout)), nil
}

// CollectSince collects all files (when prevRev == "") or diff-tree changes since prevRev.
func (g *GitRepoConnector) CollectSince(prevRev string) (VCSBatch, error) {
	head, err := g.HeadRevision()
	if err != nil {
		return VCSBatch{}, err
	}
	if prevRev != "" && prevRev == head {
		return VCSBatch{Revision: head}, nil
	}

	batch := VCSBatch{Revision: head}
	var pathsToFetch []string

	if prevRev == "" {
		out, err := g.runner.Run("git", []string{"ls-tree", "-r", "-z", "--name-only", head}, g.rootDir)
		if err != nil || out.ExitCode != 0 {
			return VCSBatch{}, domain.NewError(domain.ErrKindStorage, "git ls-tree failed: "+strings.TrimSpace(out.Stderr))
		}
		for _, tok := range bytes.Split(out.Stdout, []byte{0}) {
			if len(tok) > 0 {
				pathsToFetch = append(pathsToFetch, string(tok))
			}
		}
	} else {
		out, err := g.runner.Run("git", []string{"diff-tree", "--no-commit-id", "--name-status", "-r", "-M", "-z", prevRev, head}, g.rootDir)
		if err != nil || out.ExitCode != 0 {
			return VCSBatch{}, domain.NewError(domain.ErrKindStorage, "git diff-tree failed: "+strings.TrimSpace(out.Stderr))
		}
		var tokens []string
		for _, tok := range bytes.Split(out.Stdout, []byte{0}) {
			if len(tok) > 0 {
				tokens = append(tokens, string(tok))
			}
		}
		for i := 0; i < len(tokens); {
			status := tokens[i]
			if strings.HasPrefix(status, "R") && i+2 < len(tokens) {
				oldPath, newPath := tokens[i+1], tokens[i+2]
				batch.DeletedIDs = append(batch.DeletedIDs, g.sourceID+":"+filepath.ToSlash(oldPath))
				pathsToFetch = append(pathsToFetch, newPath)
				i += 3
			} else if status == "D" && i+1 < len(tokens) {
				batch.DeletedIDs = append(batch.DeletedIDs, g.sourceID+":"+filepath.ToSlash(tokens[i+1]))
				i += 2
			} else if i+1 < len(tokens) {
				pathsToFetch = append(pathsToFetch, tokens[i+1])
				i += 2
			} else {
				i++
			}
		}
	}

	for _, rel := range pathsToFetch {
		out, err := g.runner.Run("git", []string{"show", head + ":" + rel}, g.rootDir)
		if err != nil || out.ExitCode != 0 {
			batch.Skipped = append(batch.Skipped, fmt.Sprintf("%s: git show failed", rel))
			continue
		}
		batch.Files = append(batch.Files, ScannedVCSFile{
			RelativePath: filepath.ToSlash(rel),
			Bytes:        out.Stdout,
		})
	}
	return batch, nil
}

// SvnConnector performs full and incremental revision collection over an SVN working copy/URL.
type SvnConnector struct {
	sourceID string
	rootDir  string
	runner   CommandRunner
}

// NewSvnConnector creates an SVN connector for rootDir.
func NewSvnConnector(sourceID, rootDir string, runner CommandRunner) *SvnConnector {
	if runner == nil {
		runner = StdCommandRunner{}
	}
	return &SvnConnector{sourceID: sourceID, rootDir: rootDir, runner: runner}
}

// HeadRevision returns the current SVN revision number.
func (s *SvnConnector) HeadRevision() (string, error) {
	out, err := s.runner.Run("svn", []string{"info", "--show-item", "revision"}, s.rootDir)
	if err != nil {
		return "", domain.WrapError(domain.ErrKindStorage, "svn info", err)
	}
	if out.ExitCode != 0 {
		return "", domain.NewError(domain.ErrKindStorage, "svn info failed: "+strings.TrimSpace(out.Stderr))
	}
	return strings.TrimSpace(string(out.Stdout)), nil
}

// CollectSince collects all SVN files or changed paths since prevRev.
func (s *SvnConnector) CollectSince(prevRev string) (VCSBatch, error) {
	head, err := s.HeadRevision()
	if err != nil {
		return VCSBatch{}, err
	}
	if prevRev != "" && prevRev == head {
		return VCSBatch{Revision: head}, nil
	}
	batch := VCSBatch{Revision: head}
	var paths []string
	if prevRev == "" {
		out, err := s.runner.Run("svn", []string{"list", "-R"}, s.rootDir)
		if err != nil || out.ExitCode != 0 {
			return VCSBatch{}, domain.NewError(domain.ErrKindStorage, "svn list failed: "+strings.TrimSpace(out.Stderr))
		}
		for _, line := range strings.Split(string(out.Stdout), "\n") {
			p := strings.TrimSpace(line)
			if p != "" && !strings.HasSuffix(p, "/") {
				paths = append(paths, p)
			}
		}
	} else {
		out, err := s.runner.Run("svn", []string{"log", "-v", "-q", "-r", prevRev + ":" + head}, s.rootDir)
		if err != nil || out.ExitCode != 0 {
			return VCSBatch{}, domain.NewError(domain.ErrKindStorage, "svn log failed: "+strings.TrimSpace(out.Stderr))
		}
		for _, line := range strings.Split(string(out.Stdout), "\n") {
			t := strings.TrimSpace(line)
			if strings.HasPrefix(t, "D ") {
				p := strings.TrimPrefix(strings.TrimSpace(t[2:]), "/")
				batch.DeletedIDs = append(batch.DeletedIDs, s.sourceID+":"+p)
			} else if strings.HasPrefix(t, "A ") || strings.HasPrefix(t, "M ") {
				p := strings.TrimPrefix(strings.TrimSpace(t[2:]), "/")
				if p != "" {
					paths = append(paths, p)
				}
			}
		}
	}
	for _, p := range paths {
		out, err := s.runner.Run("svn", []string{"cat", "-r", head, p}, s.rootDir)
		if err != nil || out.ExitCode != 0 {
			batch.Skipped = append(batch.Skipped, p+": svn cat failed")
			continue
		}
		batch.Files = append(batch.Files, ScannedVCSFile{RelativePath: p, Bytes: out.Stdout})
	}
	return batch, nil
}
