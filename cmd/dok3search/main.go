package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/api"
	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/index"
	"github.com/LeeYudok/dok3search-go/internal/indexmgr"
	"github.com/LeeYudok/dok3search-go/internal/parser"
	"github.com/LeeYudok/dok3search-go/internal/search"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

func main() {
	if len(os.Args) > 1 {
		if os.Args[1] == "--compile-kodic" {
			if len(os.Args) != 4 {
				fmt.Fprintln(os.Stderr, "usage: dok3search --compile-kodic <mecab-ko-dic-src-dir> <out-bin>")
				os.Exit(2)
			}
			if err := runCompileKodic(os.Args[2], os.Args[3]); err != nil {
				fmt.Fprintf(os.Stderr, "compile-kodic error: %v\n", err)
				os.Exit(1)
			}
			return
		}
		fmt.Fprintf(os.Stderr, "unknown argument: %s\n", os.Args[1])
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := LoadConfigFromEnv(os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "dok3search config error: %v\n", err)
		os.Exit(1)
	}
	if err := runServer(ctx, cfg, nil); err != nil {
		fmt.Fprintf(os.Stderr, "dok3search server error: %v\n", err)
		os.Exit(1)
	}
}

func runCompileKodic(srcDir, outBin string) error {
	dict, err := analyzer.CompileKodicDir(srcDir)
	if err != nil {
		return err
	}
	if err := analyzer.SaveKodicDictionary(dict, outBin); err != nil {
		return err
	}
	fmt.Printf("compiled mecab-ko-dic dictionary to %s (entries=%d)\n", outBin, len(dict.Words.LeftID))
	return nil
}

func buildAnalyzerEngine(cfg ServerConfig) (*analyzer.Engine, error) {
	syn := analyzer.NewBuiltinSynonymTable()
	if cfg.SynonymsPath != "" {
		loaded, _, err := analyzer.LoadSynonymFile(cfg.SynonymsPath)
		if err != nil {
			return nil, err
		}
		syn = loaded
	}
	var kodic *analyzer.KodicDictionary
	if cfg.DictPath != "" {
		d, err := analyzer.LoadKodicDictionary(cfg.DictPath)
		if err != nil {
			return nil, err
		}
		kodic = d
	}
	return analyzer.NewEngine(cfg.AnalyzerProfile, kodic, syn)
}

func runServer(ctx context.Context, cfg ServerConfig, onListen func(addr string)) error {
	eng, err := buildAnalyzerEngine(cfg)
	if err != nil {
		return err
	}
	reg := parser.NewRegistry()

	var st *storage.Store
	var idx *index.Index
	var mgr *indexmgr.Manager
	var mode string
	recovered := false

	if cfg.DataDir != "" {
		mode = "pure-go-persistent"
		st, err = storage.OpenFileStore(cfg.DataDir)
		if err != nil {
			return err
		}
		mgr, recovered, err = indexmgr.OpenManager(cfg.DataDir, eng, st)
		if err != nil {
			return err
		}
		idx = mgr.Index()
	} else {
		mode = "pure-go-memory"
		st = storage.NewInMemoryStore(nil)
		idx = index.NewInMemory("gen-memory-000001", eng)
	}

	svc := search.NewService(idx, st)
	adminRT := newAdminRuntime(svc, mgr, reg, cfg.SourceDir, cfg.RefreshIntervalSecs)

	bgSyncDone := make(chan struct{})
	if cfg.SourceDir != "" {
		if cfg.DataDir != "" && cfg.FastStartup && recovered {
			go func() {
				defer close(bgSyncDone)
				if _, err := adminRT.SyncAll("startup-background", domain.IndexJobIncremental); err != nil {
					fmt.Fprintf(os.Stderr, "background startup refresh failed: %v\n", err)
				}
			}()
		} else {
			close(bgSyncDone)
			rec, err := adminRT.SyncAll("startup", domain.IndexJobFull)
			if err != nil {
				return err
			}
			if len(rec.SkippedFiles) > 0 {
				fmt.Fprintf(os.Stderr, "local files skipped: %d\n", len(rec.SkippedFiles))
			}
		}
	} else {
		close(bgSyncDone)
	}

	defaultPrincipal := domain.AnonymousPublic()
	if cfg.EnableAdmin {
		defaultPrincipal = domain.LocalAdmin()
	}

	var adminPorts api.AdminPorts
	if cfg.EnableAdmin {
		adminPorts = adminRT
	}

	staticDir := resolveStaticDir(cfg.StaticDir)
	handler := api.NewHandler(api.Config{
		Search:           svc,
		DefaultPrincipal: defaultPrincipal,
		Mode:             mode,
		Auth:             cfg.Auth,
		StaticDir:        staticDir,
		Admin:            adminPorts,
	})

	addr := fmt.Sprintf("%s:%d", cfg.Bind, cfg.Port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}
	if onListen != nil {
		onListen(ln.Addr().String())
	}
	fmt.Printf("dok3search-go listening on http://%s (docs=%d, mode=%s, static=%s)\n", ln.Addr().String(), idx.DocCount(), mode, staticDir)

	// Optional periodic incremental refresh worker.
	workerDone := make(chan struct{})
	if cfg.RefreshIntervalSecs > 0 {
		go func() {
			defer close(workerDone)
			ticker := time.NewTicker(time.Duration(cfg.RefreshIntervalSecs) * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if _, err := adminRT.SyncAll("periodic", domain.IndexJobIncremental); err != nil {
						fmt.Fprintf(os.Stderr, "periodic refresh failed: %v\n", err)
					}
				}
			}
		}()
	} else {
		close(workerDone)
	}

	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
		<-workerDone
		<-bgSyncDone
		return nil
	}
}
