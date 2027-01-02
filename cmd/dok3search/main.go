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

	"github.com/LeeYudok/dok3search-go/internal/agent"
	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/api"
	"github.com/LeeYudok/dok3search-go/internal/classifier"
	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/embedding"
	"github.com/LeeYudok/dok3search-go/internal/index"
	"github.com/LeeYudok/dok3search-go/internal/indexmgr"
	"github.com/LeeYudok/dok3search-go/internal/search"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

func main() {
	cliMode := "http"
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "--version":
			fmt.Printf("dok3search %s\n", Version)
			return
		case "--compile-kodic":
			if len(os.Args) != 4 {
				fmt.Fprintln(os.Stderr, "usage: dok3search --compile-kodic <mecab-ko-dic-src-dir> <out-bin>")
				os.Exit(2)
			}
			if err := runCompileKodic(os.Args[2], os.Args[3]); err != nil {
				fmt.Fprintf(os.Stderr, "compile-kodic error: %v\n", err)
				os.Exit(1)
			}
			return
		case "--mcp-stdio":
			if len(os.Args) != 2 {
				fmt.Fprintln(os.Stderr, "--mcp-stdio cannot be combined with other arguments")
				os.Exit(2)
			}
			cliMode = "mcp-stdio"
		case "--acp-stdio":
			if len(os.Args) != 2 {
				fmt.Fprintln(os.Stderr, "--acp-stdio cannot be combined with other arguments")
				os.Exit(2)
			}
			cliMode = "acp-stdio"
		case "--windows-service":
			if len(os.Args) != 2 {
				fmt.Fprintln(os.Stderr, "--windows-service cannot be combined with other arguments")
				os.Exit(2)
			}
			cliMode = "windows-service"
		default:
			fmt.Fprintf(os.Stderr, "unknown argument: %s\n", os.Args[1])
			os.Exit(2)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := LoadConfigFromEnv(os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "dok3search config error: %v\n", err)
		os.Exit(1)
	}
	if cliMode == "windows-service" {
		if err := runWindowsService(cfg); err != nil {
			fmt.Fprintf(os.Stderr, "dok3search windows-service error: %v\n", err)
			os.Exit(1)
		}
		return
	}
	closeLog := startLogFile(cfg.Log)
	defer closeLog()
	fail := func(what string, err error) {
		logTo(os.Stderr, "ERROR", "dok3search %s error: %v", what, err)
		closeLog()
		os.Exit(1)
	}
	if cliMode == "mcp-stdio" || cliMode == "acp-stdio" {
		if err := runStdioAgent(cliMode, cfg); err != nil {
			fail(cliMode, err)
		}
		return
	}
	if err := runServer(ctx, cfg, nil); err != nil {
		fail("server", err)
	}
}

func runStdioAgent(cliMode string, cfg ServerConfig) error {
	eng, err := buildAnalyzerEngine(cfg)
	if err != nil {
		return err
	}
	reg, err := buildParserRegistry(cfg)
	if err != nil {
		return err
	}
	var st *storage.Store
	var idx *index.Index
	var mgr *indexmgr.Manager
	var mode string
	if cfg.DataDir != "" {
		mode = "pure-go-persistent"
		st, err = storage.OpenFileStore(cfg.DataDir)
		if err != nil {
			return err
		}
		var recovered bool
		mgr, recovered, err = indexmgr.OpenManager(cfg.DataDir, eng, st)
		if err != nil {
			return err
		}
		defer mgr.Close()
		idx = mgr.Index()
		svc := search.NewService(idx, st)
		svc.ASTGrepPath = cfg.ASTGrepPath
		rt := newAdminRuntime(svc, mgr, reg, cfg.DataDir, cfg.SourceDir, 0, nil)
		rt.configureLive(cfg)
		if cfg.SourceDir != "" && !recovered {
			if _, err := rt.SyncAll("startup", domain.IndexJobFull); err != nil {
				return err
			}
		}
		return serveStdioProtocol(cliMode, svc, mode)
	}
	mode = "pure-go-memory"
	st = storage.NewInMemoryStore(nil)
	idx = index.NewInMemory("gen-memory-000001", eng)
	svc := search.NewService(idx, st)
	svc.ASTGrepPath = cfg.ASTGrepPath
	if cfg.SourceDir != "" {
		rt := newAdminRuntime(svc, nil, reg, "", cfg.SourceDir, 0, nil)
		rt.configureLive(cfg)
		if _, err := rt.SyncAll("startup", domain.IndexJobFull); err != nil {
			return err
		}
	} else {
		seedDocs, seedOrig, seedNames := loadSeedDocuments(cfg.DesignDir)
		_, _ = st.ReplaceAllBatch(seedDocs, seedOrig, seedNames)
		for _, d := range st.ListDocuments() {
			idx.UpsertDocument(d)
		}
		idx.Commit(nil)
	}
	return serveStdioProtocol(cliMode, svc, mode)
}

func serveStdioProtocol(cliMode string, svc *search.Service, mode string) error {
	if cliMode == "mcp-stdio" {
		logTo(os.Stderr, "INFO", "dok3search MCP stdio ready (docs=%d, mode=%s)", svc.Index().DocCount(), mode)
		return agent.NewMCPServer(svc, domain.AnonymousPublic()).ServeReaderWriter(os.Stdin, os.Stdout)
	}
	logTo(os.Stderr, "INFO", "dok3search ACP stdio ready (docs=%d, mode=%s)", svc.Index().DocCount(), mode)
	return agent.NewACPAdapter(svc).ServeIO(domain.AnonymousPublic(), os.Stdin, os.Stdout)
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
		if cfg.UserDictPath != "" {
			userEntries, err := analyzer.LoadUserDictCSV(cfg.UserDictPath)
			if err != nil {
				return nil, err
			}
			d = analyzer.MergeUserEntries(d, userEntries)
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
	reg, err := buildParserRegistry(cfg)
	if err != nil {
		return err
	}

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
		defer mgr.Close()
		idx = mgr.Index()
	} else {
		mode = "pure-go-memory"
		st = storage.NewInMemoryStore(nil)
		idx = index.NewInMemory("gen-memory-000001", eng)
	}

	var llm *classifier.OfflineLLMClassifier
	if cfg.ClassifierEndpoint != "" {
		llm, err = classifier.NewOfflineLLMClassifier(cfg.ClassifierEndpoint, cfg.ClassifierModel)
		if err != nil {
			return err
		}
	}

	svc := search.NewService(idx, st)
	svc.ASTGrepPath = cfg.ASTGrepPath
	adminRT := newAdminRuntime(svc, mgr, reg, cfg.DataDir, cfg.SourceDir, cfg.RefreshIntervalSecs, llm)
	adminRT.configureLive(cfg)
	if cfg.Embedding.Endpoint != "" {
		vectors, err := embedding.Start(idx, cfg.DataDir, cfg.Embedding, func(msg string) { logTo(os.Stderr, "INFO", "%s", msg) })
		if err != nil {
			return err
		}
		defer vectors.Close()
	}

	bgSyncDone := make(chan struct{})
	if cfg.SourceDir != "" {
		if cfg.DataDir != "" && cfg.FastStartup && recovered {
			go func() {
				defer close(bgSyncDone)
				if _, err := adminRT.SyncAll("startup-background", domain.IndexJobIncremental); err != nil {
					logTo(os.Stderr, "ERROR", "background startup refresh failed: %v", err)
				}
			}()
		} else {
			close(bgSyncDone)
			rec, err := adminRT.SyncAll("startup", domain.IndexJobFull)
			if err != nil {
				return err
			}
			if len(rec.SkippedFiles) > 0 {
				logTo(os.Stderr, "WARN", "local files skipped: %d", len(rec.SkippedFiles))
			}
		}
	} else {
		close(bgSyncDone)
		seedDocs, seedOrig, seedNames := loadSeedDocuments(cfg.DesignDir)
		_, _ = st.ReplaceAllBatch(seedDocs, seedOrig, seedNames)
		for _, d := range st.ListDocuments() {
			idx.UpsertDocument(d)
		}
		idx.Commit(nil)
	}

	defaultPrincipal := domain.AnonymousPublic()
	if cfg.EnableAdmin {
		defaultPrincipal = domain.LocalAdmin()
	}

	var adminPorts api.AdminPorts
	if cfg.EnableAdmin || cfg.AdminToken != "" {
		adminPorts = adminRT
	}

	staticDir := resolveStaticDir(cfg.StaticDir)
	handler := api.NewHandler(api.Config{
		Search:           svc,
		DefaultPrincipal: defaultPrincipal,
		Mode:             mode,
		Auth:             cfg.Auth,
		AdminToken:       cfg.AdminToken,
		StaticDir:        staticDir,
		ManualDir:        resolveManualDir(cfg.ManualDir),
		Admin:            adminPorts,
		ExtraRoutes: func(mux *http.ServeMux) {
			agent.MountRoutes(mux, agent.HTTPConfig{
				Search:    svc,
				Mode:      mode,
				MCPTokens: cfg.MCPAuth,
			})
		},
	})

	if cfg.Log.Requests && logs.Load() != nil {
		handler = logRequests(handler)
	}

	addr := fmt.Sprintf("%s:%d", cfg.Bind, cfg.Port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}
	if onListen != nil {
		onListen(ln.Addr().String())
	}
	logTo(os.Stdout, "INFO", "dok3search-go listening on http://%s (docs=%d, mode=%s, static=%s)", ln.Addr().String(), idx.DocCount(), mode, staticDir)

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
						logTo(os.Stderr, "ERROR", "periodic refresh failed: %v", err)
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
		ErrorLog:          httpErrorLog(),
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
