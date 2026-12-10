package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/specscore/codegrapher/browserapi"
	"github.com/specscore/codegrapher/freshness"
	"github.com/specscore/codegrapher/indexer"
	"github.com/specscore/codegrapher/intelligence"
	"github.com/specscore/codegrapher/mcp"
	"github.com/spf13/cobra"
)

// newServeCmd builds the composable foreground server. Capability flags narrow
// selection; no capability flags means every capability in this build.
func newServeCmd() *cobra.Command {
	var pathFlag string
	var mcpFlag bool
	var watchFlag bool
	var apiFlag bool
	var noWatch bool
	var verbose bool
	var apiListen string
	var apiTLSCert string
	var apiTLSKey string
	var apiPublicAuthority string
	var apiExternalTLS bool
	var corsOrigins []string
	var intelligenceFlag bool
	var intelligenceCacheDir string

	var refresh bool

	cmd := &cobra.Command{
		Use:   "serve [path]",
		Short: "Serve CodeGrapher capabilities in the foreground",
		Long: `Serve CodeGrapher capabilities in the foreground.

With watch (part of the default capability set, or --watch) serve owns a
read-write handle and keeps the index current. With only --mcp and/or --api
(no --watch) it keeps a single read-only handle, which never modifies the index
and holds no lock while idle; --refresh then runs a sync once before serving.
--refresh is rejected together with watch.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if envTruthy(os.Getenv("CODEGRAPH_DAEMON_INTERNAL")) {
				return errors.New("CODEGRAPH_DAEMON_INTERNAL is obsolete; use 'codegrapher daemon start' for background service")
			}
			explicitCapability := cmd.Flags().Changed("mcp") || cmd.Flags().Changed("watch") || cmd.Flags().Changed("api")
			selected := selectServeCapabilities(explicitCapability, mcpFlag, watchFlag, apiFlag, noWatch)
			mcpEnabled, watchEnabled, apiEnabled := selected.mcp, selected.watch, selected.api
			if !mcpEnabled && !watchEnabled && !apiEnabled {
				return errors.New("no serve capability selected")
			}
			if refresh && watchEnabled {
				return errors.New("--refresh has no effect when serving with watch (the default capability set includes it): the watcher owns a read-write handle and keeps the index current; use --mcp and/or --api without --watch for a read-only server, or drop --refresh")
			}

			projectArgs := args
			if pathFlag != "" {
				projectArgs = []string{pathFlag}
			}
			projectPath := resolveArg(projectArgs)
			if mismatch := indexer.DetectWorktreeIndexMismatch(watchStartPath(projectArgs), projectPath); mismatch != nil {
				return fmt.Errorf("cannot serve a different git worktree's index:\n%s", indexer.WorktreeMismatchWarning(*mismatch))
			}
			if !indexer.IsInitialized(projectPath) {
				return fmt.Errorf("CodeGraph not initialized in %s; run 'codegrapher init' there first", projectPath)
			}

			ctx, stopSignals := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stopSignals()
			var owner *freshness.Owner
			var output *watchOutput
			if watchEnabled {
				watchStdout := cmd.OutOrStdout()
				if mcpEnabled {
					watchStdout = cmd.ErrOrStderr()
				}
				output = newWatchOutput(watchStdout, cmd.ErrOrStderr(), verbose)
				var err error
				owner, err = startForegroundWatch(ctx, projectPath, output)
				if err != nil {
					if ctx.Err() != nil {
						return nil
					}
					return err
				}
				defer func() {
					_ = owner.Close()
					output.stopped(projectPath)
				}()
			}

			idx := (*indexer.Indexer)(nil)
			if owner != nil {
				idx = owner.Indexer()
			} else {
				var err error
				idx, err = openIndexForRead(projectPath, refresh)
				if err != nil {
					return fmt.Errorf("open served index: %w", err)
				}
				defer func() { _ = idx.Close() }()
			}

			participants := make([]func(context.Context) error, 0, 3)
			if owner != nil {
				participants = append(participants, owner.Wait)
			}
			if mcpEnabled {
				backend := mcp.NewMultiBackend(idx.Stores(), projectPath)
				var serverOpts []mcp.ServerOption
				if intelligenceFlag || envTruthy(os.Getenv("CODEGRAPH_MCP_INTELLIGENCE")) {
					serverOpts = append(serverOpts, mcp.WithIntelligenceToolsVisible(true))
				}
				cacheDir := resolveIntelCacheDir(projectPath, intelligenceCacheDir)
				var baseCache intelligence.Cache
				if fc, err := intelligence.NewFileCache(cacheDir); err == nil {
					baseCache = fc
				} else {
					_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "warn: failed to initialize intelligence cache at %s (%v); using in-memory cache\n", cacheDir, err)
					baseCache = intelligence.NewMemoryCache()
				}
				if !envTruthy(os.Getenv("CODEGRAPH_NO_CCI")) {
					if cciCache, err := intelligence.NewCCICache(intelligence.CCICacheConfig{
						ProjectRoot:   projectPath,
						LocalFallback: baseCache,
					}); err == nil {
						baseCache = cciCache
					} else {
						_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "warn: failed to initialize CCI cache (%v); using local cache only\n", err)
					}
				}
				serverOpts = append(serverOpts, mcp.WithIntelligenceCache(baseCache))
				server := mcp.NewServerWithOptions(backend, serverOpts...)
				participants = append(participants, func(runCtx context.Context) error { return server.Serve(runCtx, os.Stdin, cmd.OutOrStdout()) })
			}
			if apiEnabled {
				token := strings.TrimSpace(os.Getenv("CODEGRAPH_BROWSER_TOKEN"))
				if token == "" {
					var err error
					token, err = browserapi.GenerateCredential()
					if err != nil {
						return err
					}
				}
				listener, err := openAPIListener(apiListenerSettings{
					listenAddress: apiListen, certificate: apiTLSCert, privateKey: apiTLSKey,
					publicAuthority: apiPublicAuthority, externalTLS: apiExternalTLS,
				})
				if err != nil {
					return fmt.Errorf("bind browser API: %w", err)
				}
				allowedOrigins := append([]string{}, corsOrigins...)
				for origin := range strings.SplitSeq(os.Getenv("CODEGRAPH_BROWSER_CORS_ORIGINS"), ",") {
					if origin = strings.TrimSpace(origin); origin != "" {
						allowedOrigins = append(allowedOrigins, origin)
					}
				}
				api, err := browserapi.New(idx, browserapi.Config{Token: token, AllowedOrigins: allowedOrigins, Freshness: func() freshness.Status { return servedFreshness(owner) }})
				if err != nil {
					_ = listener.Close()
					return err
				}
				revision, err := api.Revision()
				if err != nil {
					_ = listener.Close()
					return fmt.Errorf("read browser API revision: %w", err)
				}
				authority := listener.authority
				browserLink := "https://codegrapher.dev/browse/" + url.QueryEscape(authority) + "/repos/" + url.PathEscape(api.RepositoryID()) + "/revisions/" + url.PathEscape(revision) + "/tree#secret=" + url.QueryEscape(token)
				humanOut := cmd.OutOrStdout()
				if mcpEnabled {
					humanOut = cmd.ErrOrStderr()
				}
				_, _ = fmt.Fprintf(humanOut, "Browser API: %s://%s%s\nBrowser link: %s\n", listener.scheme, authority, browserapi.BasePath, browserLink)
				participants = append(participants, func(runCtx context.Context) error { return api.Serve(runCtx, listener) })
			}
			return runServeGroup(ctx, participants)
		},
	}

	cmd.Flags().StringVarP(&pathFlag, "path", "p", "", "Project path")
	cmd.Flags().BoolVar(&mcpFlag, "mcp", false, "Serve MCP over stdio")
	cmd.Flags().BoolVar(&watchFlag, "watch", false, "Keep the repository index current")
	cmd.Flags().BoolVar(&apiFlag, "api", false, "Serve the authenticated browser HTTP API")
	cmd.Flags().StringVar(&apiListen, "api-listen", "127.0.0.1:7331", "Browser API listen address")
	cmd.Flags().StringVar(&apiTLSCert, "api-tls-cert", "", "PEM certificate for direct browser API HTTPS")
	cmd.Flags().StringVar(&apiTLSKey, "api-tls-key", "", "PEM private key for direct browser API HTTPS")
	cmd.Flags().StringVar(&apiPublicAuthority, "api-public-authority", "", "Public DNS/IP authority used by the browser route")
	cmd.Flags().BoolVar(&apiExternalTLS, "api-external-tls", false, "Advertise trusted HTTPS terminated outside CodeGrapher (loopback listen only)")
	cmd.Flags().StringSliceVar(&corsOrigins, "cors-origin", nil, "Additional exact browser origin allowed by CORS")
	cmd.Flags().BoolVar(&noWatch, "no-watch", false, "Disable watching when using the default capability set")
	_ = cmd.Flags().MarkDeprecated("no-watch", "use explicit capability flags to select only the services you need")
	cmd.Flags().BoolVarP(&verbose, "verbose", "v", false, "Show watcher events, operations, timings, and batch statistics")
	cmd.Flags().BoolVar(&intelligenceFlag, "intelligence", false, "Expose intelligence tools in MCP tools/list regardless of repository size")
	cmd.Flags().StringVar(&intelligenceCacheDir, "intelligence-cache-dir", "", "Directory for persistent MCP intelligence FileCache (default: "+intelCacheDirEnv+" or <project>/.codegraph/intelligence-cache)")
	addRefreshFlag(cmd, &refresh)
	return cmd
}

type serveCapabilities struct{ mcp, watch, api bool }

func servedFreshness(owner *freshness.Owner) freshness.Status {
	if owner == nil {
		// Without a watcher there is no observation proving the filesystem still
		// matches the index, so API-only serving must remain visibly stale.
		return freshness.Status{}
	}
	return owner.Status()
}

func selectServeCapabilities(explicit, mcp, watch, api, noWatch bool) serveCapabilities {
	if !explicit {
		return serveCapabilities{mcp: true, watch: !noWatch, api: true}
	}
	if noWatch {
		watch = false
	}
	return serveCapabilities{mcp: mcp, watch: watch, api: api}
}

type mcpServer interface {
	Serve(context.Context, io.Reader, io.Writer) error
}

type freshnessSession interface {
	Wait(context.Context) error
	Close() error
}

func runCombinedServe(ctx context.Context, owner freshnessSession, server mcpServer, input io.Reader, output io.Writer) error {
	err := runServeGroup(ctx, []func(context.Context) error{owner.Wait, func(runCtx context.Context) error { return server.Serve(runCtx, input, output) }})
	_ = owner.Close()
	return err
}

func runServeGroup(ctx context.Context, participants []func(context.Context) error) error {
	if len(participants) == 0 {
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, len(participants))
	for _, participant := range participants {
		go func(run func(context.Context) error) { done <- run(runCtx) }(participant)
	}
	var first error
	completed := 0
	select {
	case first = <-done:
		completed = 1
	case <-ctx.Done():
	}
	cancel()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	for remaining := len(participants) - completed; remaining > 0; remaining-- {
		select {
		case err := <-done:
			// Participants stopping after cancellation report it; the first
			// error, captured above, is the one returned.
			_ = err
		case <-timer.C:
			if first != nil {
				return fmt.Errorf("%w; serve participant did not stop", first)
			}
			return errors.New("serve participant did not stop")
		}
	}
	return first
}

// envTruthy retains compatibility with the earlier serve environment parsing.
func envTruthy(raw string) bool {
	if raw == "" {
		return false
	}
	return raw != "0" && strings.ToLower(raw) != "false"
}
