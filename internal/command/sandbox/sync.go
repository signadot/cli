package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/signadot/cli/internal/config"
	"github.com/signadot/cli/internal/poll"
	"github.com/signadot/cli/internal/print"
	"github.com/signadot/cli/internal/spinner"
	"github.com/signadot/go-sdk/client/sandboxes"
	"github.com/signadot/go-sdk/models"
	"github.com/spf13/cobra"
)

var (
	// syncFailedGrace is how long the sync state must read failed, on every
	// read, before sync --wait gives up. It guards against a failed read the
	// operator might report only for a moment while a build starts. It is a
	// duration and not a number of reads because the control plane refreshes
	// the state less often than this command polls it, so consecutive reads
	// can be the same sample.
	syncFailedGrace = 5 * time.Second

	// syncPollDelay is the delay between reads of the sandbox while waiting.
	syncPollDelay = time.Second
)

func newSync(sandbox *config.Sandbox) *cobra.Command {
	cfg := &config.SandboxSync{Sandbox: sandbox}

	cmd := &cobra.Command{
		Use:   "sync NAME",
		Short: "Sync a manual sandbox: rebuild it from its baselines and apply held-back changes",
		Long: `Sync a sandbox whose sync.mode is manual.

The sandbox's workloads are rebuilt from the current baselines, and changes
held back until the next sync are applied. Workloads whose baselines haven't
changed don't restart. A sandbox in mode auto always follows its baselines,
so there is nothing to sync.

A sync is refused when the sandbox reports that it would fail. Fix the spec
and apply it, or use --force to sync anyway.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return sbSync(cfg, cmd.OutOrStdout(), cmd.ErrOrStderr(), args[0])
		},
	}
	cfg.AddFlags(cmd)
	return cmd
}

func sbSync(cfg *config.SandboxSync, out, log io.Writer, name string) error {
	ctx, cancel := signal.NotifyContext(context.Background(),
		os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer cancel()

	if err := cfg.InitAPIConfig(); err != nil {
		return err
	}

	params := sandboxes.NewSyncSandboxParams().
		WithContext(ctx).
		WithOrgName(cfg.Org).
		WithSandboxName(name).
		WithData(&models.SandboxSyncRequest{Force: cfg.Force})
	result, err := cfg.Client.Sandboxes.SyncSandbox(params, nil)
	if err != nil {
		return err
	}
	resp := result.Payload

	switch cfg.OutputFormat {
	case config.OutputFormatDefault:
		fmt.Fprintf(log, "Sandbox %q: %s.\n", name, resp.Message)
	case config.OutputFormatJSON:
		if err := print.RawJSON(out, newSyncOutput(resp)); err != nil {
			return err
		}
	case config.OutputFormatYAML:
		if err := print.RawYAML(out, newSyncOutput(resp)); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unsupported output format: %q", cfg.OutputFormat)
	}

	// No sync was started for a sandbox in mode auto: nothing to wait for.
	if !resp.Synced || !cfg.Wait {
		return nil
	}

	fmt.Fprintln(log)
	if err := waitForSynced(ctx, cfg, log, name); err != nil {
		if errors.Is(err, errSyncModeAuto) {
			// Nothing failed: the sandbox is rebuilt from its baselines
			// as they change, which is more than a sync does.
			fmt.Fprintf(log, "\nThe sandbox %q was set to mode auto during the sync, so there is no sync\n"+
				"to wait for: it follows its baselines.\n", name)
			return nil
		}
		var failed *syncFailedError
		var timedOut *syncTimeoutError
		switch {
		case errors.As(err, &failed) && failed.build:
			fmt.Fprintf(log, "\nThe sync failed: the sandbox's workloads could not be rebuilt from the current\n"+
				"baselines. Fix the sandbox spec and apply it, or fix the baseline and sync again.\n"+
				"To check status, run:\n\n")
		case errors.As(err, &timedOut):
			fmt.Fprintf(log, "\nThe sync was started, but it did not finish within %v. It continues in the\n"+
				"cluster. To check status, run:\n\n", cfg.WaitTimeout)
		default:
			fmt.Fprintf(log, "\nThe sync was started, but it may not have finished. To check status, run:\n\n")
		}
		fmt.Fprintf(log, "  signadot sandbox get %v\n\n", name)
		return err
	}
	fmt.Fprintf(log, "\nThe sandbox %q was synced and is ready.\n", name)
	return nil
}

// syncOutput is the sync response as -o json and -o yaml print it. The
// generated model omits its false and empty values, so it would print no
// synced field at all for a sandbox in mode auto, and a script reading it
// would get null. The API always sends these fields.
type syncOutput struct {
	Mode           models.SandboxesSyncMode   `json:"mode"`
	Synced         bool                       `json:"synced"`
	PreviousState  models.SandboxesSyncState  `json:"previousState,omitempty"`
	PreviousReason models.SandboxesSyncReason `json:"previousReason,omitempty"`
	Message        string                     `json:"message"`
}

func newSyncOutput(resp *models.SandboxSyncResponse) *syncOutput {
	return &syncOutput{
		Mode:           resp.Mode,
		Synced:         resp.Synced,
		PreviousState:  resp.PreviousState,
		PreviousReason: resp.PreviousReason,
		Message:        resp.Message,
	}
}

// syncProgress is what one read of the sandbox says about a sync in progress.
type syncProgress int

const (
	syncInProgress syncProgress = iota
	syncDone
	// syncFailed: the build at the token of the sync failed.
	syncFailed
	// syncStopped: the sandbox can't hold any more, so the sync can't
	// finish: its mode is not enforced, or it is being deleted.
	syncStopped
	// syncModeAuto: the mode was set to auto during the wait. The sandbox
	// follows its baselines, so there is no sync to wait for and nothing
	// failed.
	syncModeAuto
)

// errSyncModeAuto ends a wait whose sandbox was set to mode auto.
var errSyncModeAuto = errors.New("the sandbox was set to mode auto")

// syncProgressOf reads the progress of a sync from a sandbox and describes
// it. The sync is done when the sandbox holds what the sync built (its state
// is synced or outOfSync) and is Ready.
//
// The state is computed by the control plane against the token of the latest
// sync, so a read made right after the sync call reads syncing, and can't
// take the state of the previous build for this one.
//
// outOfSync, whatever its reason, means something changed again after the
// sync: a baseline, or a change the control plane holds back (reason
// ChangesHeldBack). The sync's own push sends the whole spec, so any change
// held back from before it reached the cluster with it.
func syncProgressOf(sb *models.Sandbox) (syncProgress, string) {
	var st *models.SandboxSyncStatus
	ready := false
	if sb.Status != nil {
		st = sb.Status.Sync
		ready = sb.Status.Ready
	}
	switch {
	case !isManual(sb):
		return syncModeAuto, "The sandbox was set to mode auto"
	case st == nil:
		return syncStopped, "the sandbox no longer reports a sync state"
	}
	switch st.State {
	case models.SandboxesSyncStateNotEnforced:
		return syncStopped, st.Message
	case models.SandboxesSyncStateFailed:
		return syncFailed, st.Message
	case models.SandboxesSyncStateSynced, models.SandboxesSyncStateOutOfSync:
		// The sandbox holds what the sync built. outOfSync says that
		// something changed again since; that is for the next sync.
	case models.SandboxesSyncStateUnknown:
		// The state can't be told: the cluster is disconnected, or a
		// workload's baseline is missing or not checked yet. Some of
		// these clear on their own, so keep waiting, but say so rather
		// than "Syncing".
		return syncInProgress, withDetail("Unknown", st.Message)
	default:
		// syncing, or a state this CLI doesn't know: the message says
		// what the sandbox waits for.
		return syncInProgress, withDetail("Syncing", st.Message)
	}
	if !ready {
		return syncInProgress, withDetail("Not Ready", sb.Status.Message)
	}
	return syncDone, withDetail("Synced", sb.Status.Message)
}

// isManual reports whether the spec of a sandbox sets the mode manual. The
// API omits the block for a sandbox in mode auto.
func isManual(sb *models.Sandbox) bool {
	return sb.Spec != nil && sb.Spec.Sync != nil &&
		sb.Spec.Sync.Mode == models.SandboxesSyncModeManual
}

func withDetail(what, detail string) string {
	if detail == "" {
		return what
	}
	return what + ": " + detail
}

// syncFailedError is the error of a wait that ended because the sync failed.
type syncFailedError struct {
	msg string
	// build is set when a build failed (syncFailed), and not when the
	// sandbox stopped holding (syncStopped).
	build bool
}

func (e *syncFailedError) Error() string {
	return withDetail("sync failed", e.msg)
}

// syncTimeoutError is the error of a wait that ended at --wait-timeout. The
// sync goes on in the cluster.
type syncTimeoutError struct {
	timeout time.Duration
	// last is the last status read, empty when none was.
	last string
}

func (e *syncTimeoutError) Error() string {
	msg := fmt.Sprintf("timed out after %v waiting for the sync", e.timeout)
	if e.last != "" {
		msg += fmt.Sprintf(" (last status: %s)", e.last)
	}
	return msg
}

// failedFor tracks how long a sync has read as failed without interruption.
type failedFor struct {
	since time.Time
}

// observe records one read at now and reports whether the sync has read as
// failed for at least grace.
func (f *failedFor) observe(failed bool, now time.Time, grace time.Duration) bool {
	if !failed {
		f.since = time.Time{}
		return false
	}
	if f.since.IsZero() {
		f.since = now
	}
	return now.Sub(f.since) >= grace
}

func waitForSynced(ctx context.Context, cfg *config.SandboxSync, log io.Writer, name string) error {
	fmt.Fprintf(log, "Waiting (up to --wait-timeout=%v) for the sync to finish...\n", cfg.WaitTimeout)

	params := sandboxes.NewGetSandboxParams().
		WithContext(ctx).
		WithOrgName(cfg.Org).
		WithSandboxName(name)

	spin := spinner.Start(log, "Sandbox status")
	defer spin.Stop()

	var (
		failed    failedFor
		failedErr error
		modeAuto  bool
		last      string
	)
	err := poll.NewPoll().
		WithDelay(syncPollDelay).
		WithTimeout(cfg.WaitTimeout).
		Until(ctx, func(ctx context.Context) bool {
			result, err := cfg.Client.Sandboxes.GetSandbox(params, nil)
			if err != nil {
				// Keep retrying in case it's a transient error. It is
				// not a read, so it neither starts nor interrupts a
				// failure.
				last = fmt.Sprintf("error: %v", err)
				spin.Message(last)
				return false
			}
			progress, msg := syncProgressOf(result.Payload)
			last = msg
			if progress == syncModeAuto {
				// The mode is read from the spec, so it is final at
				// the first read, unlike a failure.
				modeAuto = true
				spin.StopMessage(msg)
				return true
			}
			isFailed := progress == syncFailed || progress == syncStopped
			if failed.observe(isFailed, time.Now(), syncFailedGrace) {
				failedErr = &syncFailedError{msg: msg, build: progress == syncFailed}
				spin.Message(withDetail("Failed", msg))
				return true
			}
			switch progress {
			case syncDone:
				spin.StopMessage(msg)
				return true
			case syncFailed, syncStopped:
				// Not final yet: see syncFailedGrace.
				last = withDetail("Failing", msg)
				spin.Message(last)
			default:
				spin.Message(msg)
			}
			return false
		})
	switch {
	case modeAuto:
		return errSyncModeAuto
	case failedErr != nil:
		err = failedErr
	case err != nil && ctx.Err() == nil:
		// The poll gives up for two reasons only: the context, and the
		// timeout.
		err = &syncTimeoutError{timeout: cfg.WaitTimeout, last: last}
	}
	if err != nil {
		spin.StopFail()
		return err
	}
	return nil
}
