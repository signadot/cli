package sandbox

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/signadot/cli/internal/config"
	"github.com/signadot/go-sdk/models"
	"github.com/spf13/viper"
	"github.com/zalando/go-keyring"
)

// fakeAPI is an API config whose client talks to h.
func fakeAPI(t *testing.T, h http.HandlerFunc) *config.API {
	t.Helper()
	keyring.MockInit()
	t.Setenv("HOME", t.TempDir())
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	viper.Set("api_key", "key")
	viper.Set("org", "org")
	viper.Set("api_url", srv.URL)
	t.Cleanup(viper.Reset)
	return &config.API{
		Root: config.Root{DashboardURL: &url.URL{Scheme: "https", Host: "app.example.com"}},
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

// manualSandbox is a manual sandbox as GET returns it, with the given hold
// state and readiness.
func manualSandbox(hold models.SandboxesBaselineSyncHold, ready bool) *models.Sandbox {
	cluster := "c"
	return &models.Sandbox{
		Name:       "sb",
		RoutingKey: "rk",
		CreatedAt:  "2026-12-01T10:00:00Z",
		UpdatedAt:  "2026-12-01T10:00:00Z",
		Spec: &models.SandboxSpec{
			Cluster:      &cluster,
			BaselineSync: &models.SandboxBaselineSync{Mode: models.SandboxesBaselineSyncModeManual},
		},
		Status: &models.SandboxReadiness{
			Ready: ready,
			BaselineSync: &models.SandboxBaselineSyncStatus{
				Hold:  hold,
				State: models.SandboxesBaselineSyncStateSynced,
			},
		},
	}
}

// While the hold is pending the status message still describes the build the
// sync replaces, so it is not shown as the progress of the sync. A message
// about the present is.
func TestSyncProgressMessage(t *testing.T) {
	sb := manualSandbox(models.SandboxesBaselineSyncHoldPending, true)
	sb.Status.BaselineSync.Message = "fork route: a refresh would change the clone"
	if _, msg := syncProgressOf(sb); strings.Contains(msg, "refresh would change") {
		t.Errorf("stale message shown while syncing: %q", msg)
	}

	sb = manualSandbox("", false)
	sb.Status.BaselineSync.Message = "cluster disconnected"
	if _, msg := syncProgressOf(sb); msg != "Syncing: cluster disconnected" {
		t.Errorf("got %q", msg)
	}
}

func TestSyncProgressOf(t *testing.T) {
	const (
		pending = models.SandboxesBaselineSyncHoldPending
		held    = models.SandboxesBaselineSyncHoldHeld
		failed  = models.SandboxesBaselineSyncHoldFailed
	)
	edit := func(sb *models.Sandbox, f func(*models.Sandbox)) *models.Sandbox {
		f(sb)
		return sb
	}
	for _, tc := range []struct {
		name string
		sb   *models.Sandbox
		want syncProgress
	}{
		{"pending", manualSandbox(pending, true), syncInProgress},
		{"held but not ready", manualSandbox(held, false), syncInProgress},
		{"held and ready", manualSandbox(held, true), syncDone},
		{"failed", manualSandbox(failed, false), syncFailed},
		// A failing build wins over a sandbox that still reads Ready.
		{"failed and ready", manualSandbox(failed, true), syncFailed},
		{"held with a change still held back", edit(manualSandbox(held, true), func(sb *models.Sandbox) {
			sb.Status.BaselineSync.ChangesPending = true
		}), syncInProgress},
		// A disconnected cluster reports no hold state.
		{"no hold state", manualSandbox("", true), syncInProgress},
		{"not enforced", edit(manualSandbox("", true), func(sb *models.Sandbox) {
			sb.Status.BaselineSync = &models.SandboxBaselineSyncStatus{
				NotEnforced: &models.SandboxBaselineSyncNotEnforced{Message: "not enforced: old operator"},
			}
		}), syncStopped},
		{"no baseline sync status", edit(manualSandbox(held, true), func(sb *models.Sandbox) {
			sb.Status.BaselineSync = nil
		}), syncStopped},
		{"no status", edit(manualSandbox(held, true), func(sb *models.Sandbox) {
			sb.Status = nil
		}), syncStopped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, msg := syncProgressOf(tc.sb); got != tc.want {
				t.Errorf("got %v (%q), want %v", got, msg, tc.want)
			}
		})
	}
}

// A sync fails only once failed has been read without interruption for the
// grace period, however many reads that is.
func TestFailedFor(t *testing.T) {
	const grace = 5 * time.Second
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }

	var f failedFor
	for _, step := range []struct {
		sec    int
		failed bool
		want   bool
	}{
		{0, true, false},
		{1, true, false},
		{4, true, false},
		{5, false, false}, // interrupted: the count starts again
		{6, true, false},
		{10, true, false},
		{11, true, true},
		{12, false, false},
	} {
		if got := f.observe(step.failed, at(step.sec), grace); got != step.want {
			t.Errorf("at %ds (failed=%v): got %v, want %v", step.sec, step.failed, got, step.want)
		}
	}
}

// syncServer is a fake API for one sandbox: POST .../sync answers with resp
// (or refuses with code), and each GET answers with the next of gets, the
// last one repeating.
type syncServer struct {
	mu       sync.Mutex
	resp     *models.SandboxSyncResponse
	code     int
	gets     []*models.Sandbox
	nGets    int
	syncBody map[string]any
}

func (s *syncServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/sandboxes/sb/sync"):
		json.NewDecoder(r.Body).Decode(&s.syncBody)
		if s.code != 0 {
			writeJSON(w, s.code, &models.ErrorResponse{Error: "a sync would fail: boom"})
			return
		}
		writeJSON(w, http.StatusOK, s.resp)
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/sandboxes/sb"):
		i := min(s.nGets, len(s.gets)-1)
		s.nGets++
		writeJSON(w, http.StatusOK, s.gets[i])
	default:
		http.NotFound(w, r)
	}
}

func (s *syncServer) getCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.nGets
}

func syncConfig(t *testing.T, s *syncServer) *config.SandboxSync {
	t.Helper()
	oldGrace, oldDelay := syncFailedGrace, syncPollDelay
	syncFailedGrace, syncPollDelay = 50*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { syncFailedGrace, syncPollDelay = oldGrace, oldDelay })
	return &config.SandboxSync{
		Sandbox:     &config.Sandbox{API: fakeAPI(t, s.ServeHTTP)},
		Wait:        true,
		WaitTimeout: 5 * time.Second,
	}
}

var syncStarted = &models.SandboxSyncResponse{
	Mode:    models.SandboxesBaselineSyncModeManual,
	Synced:  true,
	Message: "sync started",
}

func TestSyncWaitsUntilHeldAndReady(t *testing.T) {
	const (
		pending = models.SandboxesBaselineSyncHoldPending
		held    = models.SandboxesBaselineSyncHoldHeld
	)
	s := &syncServer{resp: syncStarted, gets: []*models.Sandbox{
		manualSandbox(pending, true),
		manualSandbox(pending, false),
		manualSandbox(held, false),
		manualSandbox(held, true),
	}}
	cfg := syncConfig(t, s)
	var log strings.Builder
	if err := sbSync(cfg, io.Discard, &log, "sb"); err != nil {
		t.Fatalf("sync: %v\n%s", err, log.String())
	}
	if got := s.getCount(); got != 4 {
		t.Errorf("read the sandbox %d times, want 4", got)
	}
	if force, _ := s.syncBody["force"].(bool); force {
		t.Errorf("force was sent without --force: %v", s.syncBody)
	}
	if !strings.Contains(log.String(), "was synced and is ready") {
		t.Errorf("unexpected output:\n%s", log.String())
	}
}

// A failed read that goes away is the control plane reporting a rebuild that
// is only starting, not a failed sync.
func TestSyncWaitToleratesABriefFailure(t *testing.T) {
	s := &syncServer{resp: syncStarted, gets: []*models.Sandbox{
		manualSandbox(models.SandboxesBaselineSyncHoldFailed, false),
		manualSandbox(models.SandboxesBaselineSyncHoldPending, false),
		manualSandbox(models.SandboxesBaselineSyncHoldHeld, true),
	}}
	cfg := syncConfig(t, s)
	if err := sbSync(cfg, io.Discard, io.Discard, "sb"); err != nil {
		t.Fatalf("sync: %v", err)
	}
}

func TestSyncWaitFailsOnALastingFailure(t *testing.T) {
	sb := manualSandbox(models.SandboxesBaselineSyncHoldFailed, false)
	sb.Status.BaselineSync.Message = "fork route: image pull failed"
	s := &syncServer{resp: syncStarted, gets: []*models.Sandbox{sb}}
	cfg := syncConfig(t, s)
	start := time.Now()
	var log strings.Builder
	err := sbSync(cfg, io.Discard, &log, "sb")
	if err == nil || !strings.Contains(err.Error(), "sync failed: fork route: image pull failed") {
		t.Fatalf("got %v, want the failure with its message", err)
	}
	// A failure is not reported as a sync that may still finish.
	if !strings.Contains(log.String(), "The sync failed") || strings.Contains(log.String(), "may not have finished") {
		t.Errorf("unexpected hint:\n%s", log.String())
	}
	if got := s.getCount(); got < 2 {
		t.Errorf("failed after %d read(s), want more than one", got)
	}
	if d := time.Since(start); d < syncFailedGrace {
		t.Errorf("failed after %v, before the grace period of %v", d, syncFailedGrace)
	}
}

// A sandbox that stops holding during the wait (set to auto, being deleted,
// or on an operator that can't hold) ends the wait too, but nothing failed to
// build: the advice to fix the spec would be wrong.
func TestSyncWaitStopsWhenTheSandboxNoLongerHolds(t *testing.T) {
	sb := manualSandbox(models.SandboxesBaselineSyncHoldHeld, true)
	sb.Status.BaselineSync = nil
	s := &syncServer{resp: syncStarted, gets: []*models.Sandbox{sb}}
	cfg := syncConfig(t, s)
	var log strings.Builder
	err := sbSync(cfg, io.Discard, &log, "sb")
	if err == nil || !strings.Contains(err.Error(), "no longer reports a baseline sync state") {
		t.Fatalf("got %v, want an error saying the sandbox stopped holding", err)
	}
	if strings.Contains(log.String(), "could not be rebuilt") {
		t.Errorf("a build failure was reported:\n%s", log.String())
	}
	if !strings.Contains(log.String(), "signadot sandbox get sb") {
		t.Errorf("no hint on how to check the status:\n%s", log.String())
	}
}

func TestSyncWaitTimesOut(t *testing.T) {
	s := &syncServer{resp: syncStarted, gets: []*models.Sandbox{
		manualSandbox(models.SandboxesBaselineSyncHoldPending, false),
	}}
	cfg := syncConfig(t, s)
	cfg.WaitTimeout = 30 * time.Millisecond
	var log strings.Builder
	err := sbSync(cfg, io.Discard, &log, "sb")
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("got %v, want a timeout", err)
	}
	if !strings.Contains(err.Error(), "last status: Syncing: waiting for the workloads") {
		t.Errorf("the timeout doesn't say what was last read: %v", err)
	}
	for _, want := range []string{"did not finish within 30ms", "continues in the", "signadot sandbox get sb"} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("missing %q in:\n%s", want, log.String())
		}
	}
}

func TestSyncNoWait(t *testing.T) {
	s := &syncServer{resp: syncStarted, gets: []*models.Sandbox{
		manualSandbox(models.SandboxesBaselineSyncHoldPending, false),
	}}
	cfg := syncConfig(t, s)
	cfg.Wait = false
	cfg.Force = true
	if err := sbSync(cfg, io.Discard, io.Discard, "sb"); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if got := s.getCount(); got != 0 {
		t.Errorf("read the sandbox %d times without --wait", got)
	}
	if force, _ := s.syncBody["force"].(bool); !force {
		t.Errorf("--force was not sent: %v", s.syncBody)
	}
}

// An auto sandbox always follows its baselines: the control plane starts no
// sync, so there is nothing to wait for.
func TestSyncAutoSandboxDoesNotWait(t *testing.T) {
	s := &syncServer{
		resp: &models.SandboxSyncResponse{
			Mode:    models.SandboxesBaselineSyncModeAuto,
			Message: "the sandbox's baselineSync.mode is auto: it always follows its baselines",
		},
		gets: []*models.Sandbox{manualSandbox(models.SandboxesBaselineSyncHoldPending, false)},
	}
	cfg := syncConfig(t, s)
	var log strings.Builder
	if err := sbSync(cfg, io.Discard, &log, "sb"); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if got := s.getCount(); got != 0 {
		t.Errorf("waited on an auto sandbox (%d reads)", got)
	}
	if !strings.Contains(log.String(), "always follows its baselines") {
		t.Errorf("the control plane's message was not shown:\n%s", log.String())
	}
}

func TestSyncRefusedIsAnError(t *testing.T) {
	s := &syncServer{code: http.StatusConflict, gets: []*models.Sandbox{
		manualSandbox(models.SandboxesBaselineSyncHoldHeld, true),
	}}
	cfg := syncConfig(t, s)
	err := sbSync(cfg, io.Discard, io.Discard, "sb")
	if err == nil || !strings.Contains(err.Error(), "a sync would fail") {
		t.Fatalf("got %v, want the control plane's refusal", err)
	}
	if got := s.getCount(); got != 0 {
		t.Errorf("waited after a refused sync (%d reads)", got)
	}
}

func TestSyncJSONOutput(t *testing.T) {
	s := &syncServer{resp: syncStarted, gets: []*models.Sandbox{
		manualSandbox(models.SandboxesBaselineSyncHoldHeld, true),
	}}
	cfg := syncConfig(t, s)
	cfg.OutputFormat = config.OutputFormatJSON
	var out strings.Builder
	if err := sbSync(cfg, &out, io.Discard, "sb"); err != nil {
		t.Fatalf("sync: %v", err)
	}
	var got models.SandboxSyncResponse
	if err := json.Unmarshal([]byte(out.String()), &got); err != nil {
		t.Fatalf("output is not the sync response: %v\n%s", err, out.String())
	}
	if !got.Synced || got.Mode != models.SandboxesBaselineSyncModeManual {
		t.Errorf("got %+v", got)
	}
}

// For a sandbox in mode auto no sync is started. The output has to say so
// with synced: false, and not by leaving the field out: a script reading it
// would get null.
func TestSyncOutputAlwaysHasSynced(t *testing.T) {
	for _, format := range []config.OutputFormat{config.OutputFormatJSON, config.OutputFormatYAML} {
		t.Run(string(format), func(t *testing.T) {
			s := &syncServer{
				resp: &models.SandboxSyncResponse{
					Mode:    models.SandboxesBaselineSyncModeAuto,
					Message: "always follows its baselines",
				},
				gets: []*models.Sandbox{manualSandbox(models.SandboxesBaselineSyncHoldHeld, true)},
			}
			cfg := syncConfig(t, s)
			cfg.OutputFormat = format
			var out strings.Builder
			if err := sbSync(cfg, &out, io.Discard, "sb"); err != nil {
				t.Fatalf("sync: %v", err)
			}
			want := map[config.OutputFormat][]string{
				config.OutputFormatJSON: {`"synced": false`, `"mode": "auto"`},
				config.OutputFormatYAML: {"synced: false", "mode: auto"},
			}[format]
			for _, w := range want {
				if !strings.Contains(out.String(), w) {
					t.Errorf("missing %s in:\n%s", w, out.String())
				}
			}
			if strings.Contains(out.String(), "previousState") {
				t.Errorf("an empty previousState was printed:\n%s", out.String())
			}
		})
	}
}
