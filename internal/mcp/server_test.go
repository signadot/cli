package mcp

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/signadot/cli/internal/config"
	"github.com/zalando/go-keyring"
)

const testMetaTools = `"tools":[{"name":"t1","inputSchema":{"type":"object"}}]`

// connect runs a server against the given /meta response (status 200 with
// body, or a failure when body is empty) and returns a client session
// connected to it over in-memory transports.
func connect(t *testing.T, body string, clientOpts *mcp.ClientOptions) (*Server, *mcp.ClientSession) {
	t.Helper()
	keyring.MockInit()
	t.Setenv("HOME", t.TempDir())

	metaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/meta" || body == "" {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, body)
	}))
	t.Cleanup(metaSrv.Close)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	srv := NewServer(&config.MCP{API: &config.API{MCPURL: metaSrv.URL}})
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	go srv.run(ctx, serverTransport)

	client := mcp.NewClient(&mcp.Implementation{Name: "test"}, clientOpts)
	sess, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sess.Close() })
	return srv, sess
}

func toolNames(t *testing.T, sess *mcp.ClientSession) map[string]bool {
	t.Helper()
	res, err := sess.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range res.Tools {
		names[tool.Name] = true
	}
	return names
}

// The instructions of the hosted MCP server, taken from its metadata, are
// served in the initialize reply of the local server.
func TestInstructions(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		remoteTools      bool
	}{
		{"meta with instructions", `{` + testMetaTools + `,"instructions":"use t1"}`, "use t1", true},
		{"meta without instructions", `{` + testMetaTools + `}`, "", true},
		{"meta unreachable", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, sess := connect(t, tc.body, nil)
			if got := sess.InitializeResult().Instructions; got != tc.want {
				t.Fatalf("instructions %q, want %q", got, tc.want)
			}
			names := toolNames(t, sess)
			if !names["get_authentication_status"] {
				t.Fatalf("local tool missing in %v", names)
			}
			if names["t1"] != tc.remoteTools {
				t.Fatalf("remote tool present: %v, want %v", names["t1"], tc.remoteTools)
			}
		})
	}
}

// A change of the instructions alone neither registers tools again nor
// notifies the client of a tool list change.
func TestInstructionsChangeKeepsTools(t *testing.T) {
	var listChanged atomic.Int32
	srv, sess := connect(t, `{`+testMetaTools+`,"instructions":"use t1"}`, &mcp.ClientOptions{
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {
			listChanged.Add(1)
		},
	})
	ctx := context.Background()

	// let any notification from registering the tools at startup pass
	time.Sleep(200 * time.Millisecond)
	listChanged.Store(0)

	meta := *srv.remoteManager.Meta()
	meta.Instructions = "use t1 with care"
	srv.OnMetaChange(ctx, &meta)
	time.Sleep(200 * time.Millisecond)
	if n := listChanged.Load(); n != 0 {
		t.Fatalf("%d tool list change notifications, want 0", n)
	}

	// a tool change does notify (the check above is not vacuous)
	meta.Tools = append([]*mcp.Tool{{Name: "t2", InputSchema: map[string]any{"type": "object"}}}, meta.Tools...)
	srv.OnMetaChange(ctx, &meta)
	deadline := time.Now().Add(5 * time.Second)
	for listChanged.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no tool list change notification after a tool change")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if names := toolNames(t, sess); !names["t1"] || !names["t2"] {
		t.Fatalf("unexpected tools %v", names)
	}
}
