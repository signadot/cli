package mcp

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	authmonitor "github.com/signadot/cli/internal/auth/monitor"
	"github.com/signadot/cli/internal/config"
	"github.com/signadot/cli/internal/mcp/remote"
	"github.com/signadot/cli/internal/mcp/tools"
)

type Server struct {
	log           *slog.Logger
	mcpServer     *mcp.Server
	authMonitor   *authmonitor.Monitor
	remoteManager *remote.Remote
	tools         *tools.Tools
}

// NewServer creates a new MCP server and registers tools.
// Authentication is checked at startup and monitored continuously in the background.
// Authenticated tools are dynamically added/removed based on authentication status,
// and clients are automatically notified via tools/list_changed notifications.
func NewServer(cfg *config.MCP) *Server {
	// write logs to sterr (for an mcp server in stdio mode).
	logLevel := slog.LevelInfo
	if cfg.Debug {
		logLevel = slog.LevelDebug
	}
	log := slog.New(
		slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
			Level: logLevel,
		}),
	)

	// Create Server struct first (partial initialization)
	srv := &Server{
		log: log,
	}

	// Create remote manager (needed for the handler)
	srv.remoteManager = remote.NewRemoteManager(log, cfg)

	// Create MCP server with InitializedHandler to initilize the remote
	// manager. Note that in a stdio server, there's only one client session.
	serverOptions := &mcp.ServerOptions{
		InitializedHandler: func(ctx context.Context, req *mcp.InitializedRequest) {
			err := srv.remoteManager.Init(req.Session)
			if err != nil {
				log.Error("failed to initialize remote manager", "error", err)
			}
		},
		HasTools: true,
	}

	srv.mcpServer = mcp.NewServer(&mcp.Implementation{
		Name: "signadot-mcp-server",
	}, serverOptions)

	// Serve the hosted MCP server's instructions as our own. They come with
	// the remote metadata, which is fetched after the server is created (see
	// Run), so they are set on the initialize reply rather than in the server
	// options. Instructions are sent once per session: a later change does
	// not reach a session that is already open.
	srv.mcpServer.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			res, err := next(ctx, method, req)
			if initRes, ok := res.(*mcp.InitializeResult); ok && err == nil {
				if meta := srv.remoteManager.Meta(); meta != nil {
					initRes.Instructions = meta.Instructions
				}
			}
			return res, err
		}
	})

	// Create authentication monitor
	srv.authMonitor = authmonitor.NewMonitor(cfg.API)

	// Create and setup tools
	srv.tools = tools.NewTools(log, srv.mcpServer, srv.remoteManager)
	return srv
}

func (s *Server) Run(ctx context.Context) error {
	return s.run(ctx, &mcp.StdioTransport{})
}

func (s *Server) run(ctx context.Context, transport mcp.Transport) error {
	// Setup tools
	s.tools.Setup()

	// Start remote metadata monitoring in the background
	s.remoteManager.SetCallback(s.OnMetaChange)
	go s.remoteManager.Run(ctx, 30*time.Second)

	// Wait for the first remote metadata fetch attempt before running the
	// mcp server (avoid sending tools/list_changed notifications right after
	// startup). If it failed (offline, hosted MCP unavailable), run anyway
	// with the local tools: remote tools are added once a later fetch
	// succeeds.
	select {
	case <-s.remoteManager.FirstFetchDone():
	case <-ctx.Done():
		return ctx.Err()
	}

	// Start authentication monitoring in the background
	s.authMonitor.SetCallback(s.OnAuthChange)
	go s.authMonitor.Run(ctx, 5*time.Second)

	// Run the mcp server
	return s.mcpServer.Run(ctx, transport)
}

func (s *Server) OnMetaChange(ctx context.Context, meta *remote.Meta) {
	// Update tools
	s.tools.Update(ctx, meta)
}

func (s *Server) OnAuthChange(ctx context.Context, _ bool) {
	// Update tools
	s.tools.Update(ctx, s.remoteManager.Meta())
}
