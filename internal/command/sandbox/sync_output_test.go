package sandbox

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/signadot/cli/internal/config"
	"github.com/signadot/go-sdk/models"
)

// manualSandboxJSON is a manual sandbox as the API returns it. It is written
// out as JSON, and not built from the models, so that these tests fail if the
// go-sdk in use doesn't know the field.
const manualSandboxJSON = `{
  "name": "sb",
  "routingKey": "rk",
  "createdAt": "2026-12-01T10:00:00Z",
  "updatedAt": "2026-12-01T10:00:00Z",
  "spec": {
    "cluster": "c",
    "description": "d",
    "sync": {"mode": "manual"},
    "forks": [{
      "forkOf": {"kind": "Deployment", "name": "route", "namespace": "hotrod"},
      "customizations": {"images": [{"image": "acme/route:1"}]}
    }]
  },
  "status": {
    "ready": true,
    "reason": "Ready",
    "message": "Sandbox is ready",
    "sync": {
      "state": "outOfSync",
      "reason": "BaselineChanged",
      "message": "fork route: the baseline changed",
      "syncedAt": "2026-12-01T10:05:00Z"
    }
  }
}`

// roundTripServer serves manualSandboxJSON on GET and records the spec of
// what is applied with PUT.
func roundTripServer(t *testing.T, applied *map[string]any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			io.WriteString(w, manualSandboxJSON)
		case http.MethodPut:
			var body struct {
				Spec map[string]any `json:"spec"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decoding the applied sandbox: %v", err)
			}
			*applied = body.Spec
			io.WriteString(w, manualSandboxJSON)
		default:
			http.NotFound(w, r)
		}
	}
}

// A sandbox read with get and applied again keeps spec.sync. On an
// update the control plane keeps the current mode when the block is missing,
// so a client that dropped the field would do no harm there. It would on a
// create: the output of get applied after a delete, or under another name,
// would make an auto sandbox out of a manual one without saying so. A CLI
// older than this one drops the field.
func TestGetThenApplyKeepsSync(t *testing.T) {
	for _, format := range []config.OutputFormat{config.OutputFormatYAML, config.OutputFormatJSON} {
		t.Run(string(format), func(t *testing.T) {
			var applied map[string]any
			api := fakeAPI(t, roundTripServer(t, &applied))
			api.OutputFormat = format

			var got bytes.Buffer
			if err := get(&config.SandboxGet{Sandbox: &config.Sandbox{API: api}}, &got, "sb"); err != nil {
				t.Fatalf("get: %v", err)
			}
			file := filepath.Join(t.TempDir(), "sb."+string(format))
			if err := os.WriteFile(file, got.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}

			cfg := &config.SandboxApply{Sandbox: &config.Sandbox{API: api}, Filename: file}
			if err := apply(cfg, io.Discard, io.Discard, nil); err != nil {
				t.Fatalf("apply of the get output: %v\n%s", err, got.String())
			}
			bs, _ := applied["sync"].(map[string]any)
			if bs["mode"] != "manual" {
				t.Errorf("applied spec.sync = %v, want mode manual\nget output:\n%s",
					applied["sync"], got.String())
			}
		})
	}
}

// The spec rendered by --dry-run=client is what apply would send, so it has
// to carry the mode too.
func TestDryRunKeepsSync(t *testing.T) {
	const doc = `name: sb
spec:
  cluster: c
  sync:
    mode: manual
`
	got := render(t, writeTemp(t, "sandbox.yaml", doc))
	if !strings.Contains(got, "sync:\n    mode: manual") {
		t.Errorf("rendered spec lost sync:\n%s", got)
	}
}

func decodeSandbox(t *testing.T, doc string) *models.Sandbox {
	t.Helper()
	var sb models.Sandbox
	if err := json.Unmarshal([]byte(doc), &sb); err != nil {
		t.Fatal(err)
	}
	return &sb
}

func TestSyncSummary(t *testing.T) {
	manual := func(status string) string {
		return `{"spec": {"cluster": "c", "sync": {"mode": "manual"}},
			"status": {"ready": true` + status + `}}`
	}
	for _, tc := range []struct {
		name, doc, want, wantWithReason string
	}{
		{"no block", `{"spec": {"cluster": "c"}, "status": {"ready": true}}`, "auto", "auto"},
		{"explicit auto", `{"spec": {"cluster": "c", "sync": {"mode": "auto"}}, "status": {"ready": true}}`, "auto", "auto"},
		{"no status", `{"spec": {"cluster": "c", "sync": {"mode": "manual"}}}`, "manual", "manual"},
		{"synced", manual(`, "sync": {"state": "synced"}`), "manual (synced)", "manual (synced)"},
		{"syncing", manual(`, "sync": {"state": "syncing"}`), "manual (syncing)", "manual (syncing)"},
		{"out of sync", manual(`, "sync": {"state": "outOfSync", "reason": "ChangesHeldBack"}`),
			"manual (outOfSync)", "manual (outOfSync: ChangesHeldBack)"},
		{"would fail", manual(`, "sync": {"state": "outOfSync", "reason": "SyncWouldFail"}`),
			"manual (outOfSync)", "manual (outOfSync: SyncWouldFail)"},
		{"failed", manual(`, "sync": {"state": "failed", "reason": "BuildFailed"}`),
			"manual (failed)", "manual (failed: BuildFailed)"},
		{"cluster disconnected", manual(`, "sync": {"state": "unknown", "reason": "ClusterDisconnected", "message": "cluster disconnected"}`),
			"manual (unknown)", "manual (unknown: ClusterDisconnected)"},
		{"not enforced", manual(`, "sync": {"state": "notEnforced", "reason": "OperatorUnsupported", "message": "not enforced: old operator"}`),
			"manual (notEnforced)", "manual (notEnforced: OperatorUnsupported)"},
		// A state or a reason this CLI doesn't know is shown as it is.
		{"unknown values", manual(`, "sync": {"state": "somethingNew", "reason": "SomethingElse"}`),
			"manual (somethingNew)", "manual (somethingNew: SomethingElse)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sb := decodeSandbox(t, tc.doc)
			if got := syncSummary(sb, false); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
			if got := syncSummary(sb, true); got != tc.wantWithReason {
				t.Errorf("with the reason: got %q, want %q", got, tc.wantWithReason)
			}
		})
	}
}

func TestGetPrintsSync(t *testing.T) {
	details := func(t *testing.T, sb *models.Sandbox) string {
		t.Helper()
		api := fakeAPI(t, http.NotFound)
		var out bytes.Buffer
		if err := printSandboxDetails(&config.Sandbox{API: api}, &out, sb); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	wantLines := func(t *testing.T, got string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Errorf("missing %q in:\n%s", w, got)
			}
		}
	}

	t.Run("manual", func(t *testing.T) {
		got := details(t, decodeSandbox(t, manualSandboxJSON))
		wantLines(t, got,
			"Sync:             manual (outOfSync: BaselineChanged)",
			"Sync Message:     fork route: the baseline changed",
			"Synced At:        ",
		)
	})
	t.Run("not enforced", func(t *testing.T) {
		sb := decodeSandbox(t, manualSandboxJSON)
		sb.Status.Sync = &models.SandboxSyncStatus{
			State:   models.SandboxesSyncStateNotEnforced,
			Reason:  models.SandboxesSyncReasonOperatorUnsupported,
			Message: "not enforced: old operator",
		}
		got := details(t, sb)
		wantLines(t, got,
			"Sync:             manual (notEnforced: OperatorUnsupported)",
			"Sync Message:     not enforced: old operator",
		)
		if strings.Contains(got, "Synced At") {
			t.Errorf("synced at printed for a sandbox that is not held:\n%s", got)
		}
	})
	t.Run("auto", func(t *testing.T) {
		sb := decodeSandbox(t, manualSandboxJSON)
		sb.Spec.Sync = nil
		sb.Status.Sync = nil
		got := details(t, sb)
		wantLines(t, got, "Sync:             auto")
		if strings.Contains(got, "Sync Message") || strings.Contains(got, "Synced At") {
			t.Errorf("sync details printed for an auto sandbox:\n%s", got)
		}
	})
}

func TestListPrintsSync(t *testing.T) {
	auto := decodeSandbox(t, manualSandboxJSON)
	auto.Name = "follows"
	auto.Spec.Sync = nil
	auto.Status.Sync = nil

	var out bytes.Buffer
	if err := printSandboxTable(&out, []*models.Sandbox{decodeSandbox(t, manualSandboxJSON), auto}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d lines:\n%s", len(lines), out.String())
	}
	for i, want := range []string{"SYNC", "manual (outOfSync)", "auto"} {
		if !strings.Contains(lines[i], want) {
			t.Errorf("line %d is missing %q:\n%s", i, want, out.String())
		}
	}
	// The table has no room for the reason, and the old header is gone.
	if strings.Contains(out.String(), "BaselineChanged") || strings.Contains(out.String(), "BASELINE") {
		t.Errorf("unexpected table:\n%s", out.String())
	}
}

// An apply of a manual sandbox to a cluster that can't hold it is accepted,
// and the sandbox follows its baselines: the only place the user is told is
// the status of the returned sandbox.
func TestApplyWarnsWhenSyncIsNotEnforced(t *testing.T) {
	const notEnforced = "not enforced: the operator in cluster \"c\" does not support baseline sync"
	run := func(t *testing.T, status *models.SandboxSyncStatus) string {
		t.Helper()
		cfg := fakeApplyConfig(t, "name: sb\nspec:\n  cluster: c\n  sync:\n    mode: manual\n",
			func(w http.ResponseWriter, r *http.Request) {
				sb := decodeSandbox(t, manualSandboxJSON)
				sb.Status.Sync = status
				writeJSON(w, http.StatusOK, sb)
			})
		var log strings.Builder
		if err := apply(cfg, io.Discard, &log, nil); err != nil {
			t.Fatalf("apply: %v", err)
		}
		return log.String()
	}

	got := run(t, &models.SandboxSyncStatus{
		State:   models.SandboxesSyncStateNotEnforced,
		Reason:  models.SandboxesSyncReasonOperatorUnsupported,
		Message: notEnforced,
	})
	if !strings.Contains(got, "Warning: sync "+notEnforced) {
		t.Errorf("no warning:\n%s", got)
	}

	got = run(t, &models.SandboxSyncStatus{State: models.SandboxesSyncStateSyncing})
	if strings.Contains(got, "Warning") {
		t.Errorf("warning for an enforced sandbox:\n%s", got)
	}
}
