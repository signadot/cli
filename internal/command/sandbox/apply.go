package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/signadot/cli/internal/builder"
	"github.com/signadot/cli/internal/clio"
	"github.com/signadot/cli/internal/config"
	"github.com/signadot/cli/internal/devbox"
	sbmapi "github.com/signadot/cli/internal/locald/api/sandboxmanager"
	sbmgr "github.com/signadot/cli/internal/locald/sandboxmanager"
	"github.com/signadot/cli/internal/print"
	"github.com/signadot/cli/internal/utils"
	"github.com/signadot/go-sdk/client/sandboxes"
	"github.com/signadot/go-sdk/models"

	"github.com/spf13/cobra"
	k8syaml "sigs.k8s.io/yaml"
)

func newApply(sandbox *config.Sandbox) *cobra.Command {
	cfg := &config.SandboxApply{Sandbox: sandbox}

	cmd := &cobra.Command{
		Use:   "apply -f FILENAME [ --set var1=val1 --set var2=val2 ... ]",
		Short: "Create or update a sandbox with variable expansion",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return apply(cfg, cmd.OutOrStdout(), cmd.ErrOrStderr(), args)
		},
	}
	cfg.AddFlags(cmd)
	return cmd
}

func apply(cfg *config.SandboxApply, out, log io.Writer, args []string) error {
	ctx, cancel := signal.NotifyContext(context.Background(),
		os.Interrupt, syscall.SIGTERM, syscall.SIGTERM, syscall.SIGHUP)
	defer cancel()

	if cfg.Filename == "" {
		return errors.New("must specify sandbox request file with '-f' flag")
	}
	if cfg.DryRun == config.DryRunServer {
		return errors.New("--dry-run=server is not available yet; " +
			"use --dry-run=client to render and validate locally")
	}

	// Render before authenticating, so that --dry-run=client works with no
	// credentials at all and a spec that cannot be rendered fails the same way
	// whether or not the caller is logged in.
	req, err := loadRequest(cfg)
	if err != nil {
		return err
	}
	if req.Spec == nil {
		return fmt.Errorf("sandbox must specify a spec")
	}
	if req.Spec.Cluster == nil {
		return fmt.Errorf("sandbox spec must specify cluster")
	}
	if cfg.DryRun == config.DryRunClient {
		return writeRenderedSpec(cfg, out, req)
	}

	if err := cfg.InitAPIConfig(); err != nil {
		return err
	}

	var status *sbmapi.StatusResponse
	if len(req.Spec.Local) > 0 || req.Spec.Routing != nil && len(req.Spec.Routing.Forwards) > 0 {
		// Validate sandboxmanager is running and connected to the right cluster
		status, err = sbmgr.ValidateSandboxManager(req.Spec.Cluster)
		if err != nil {
			return err
		}

		// Set devbox ID for local sandboxes
		sb, err := builder.
			BuildSandbox(req.Name, builder.WithData(*req)).
			SetDevboxID(status.DevboxSession.DevboxId).
			Build()
		if err != nil {
			return err
		}
		req = &sb
	}

	// Send the request to the SaaS
	params := sandboxes.NewApplySandboxParams().
		WithContext(ctx).
		WithOrgName(cfg.Org).
		WithSandboxName(req.Name).
		WithData(req)
	result, err := cfg.Client.Sandboxes.ApplySandbox(params, nil)
	if err != nil {
		return err
	}
	resp := result.Payload

	fmt.Fprintf(log, "Created sandbox %q (routing key: %s) in cluster %q.\n\n",
		req.Name, resp.RoutingKey, *req.Spec.Cluster)
	warnBaselineSyncNotEnforced(log, resp)

	if len(req.Spec.Local) > 0 && status.OperatorInfo == nil {
		id, err := devbox.GetID(ctx, cfg.API, false, "" /* name set on connect */)
		if err != nil {
			return err
		}
		_ = id
	}

	if cfg.Wait {
		// Wait for the sandbox to be ready.
		// store latest resp for output below
		readyResp, err := utils.WaitForSandboxReady(ctx, cfg.API, log, resp.Name, cfg.WaitTimeout)
		if readyResp != nil {
			resp = readyResp
		}
		if err != nil {
			// resp is the latest sandbox we got (from the apply if none
			// from waiting)
			writeOutput(cfg, out, resp)
			fmt.Fprintf(log, "\nThe sandbox was applied, but it may not be ready yet. To check status, run:\n\n")
			fmt.Fprintf(log, "  signadot sandbox get %v\n\n", req.Name)
			return err
		}
		writeOutput(cfg, out, resp)
		fmt.Fprintf(log, "\nThe sandbox %q was applied and is ready.\n", resp.Name)
		return nil
	}
	return writeOutput(cfg, out, resp)
}

// warnBaselineSyncNotEnforced says so when the applied sandbox asks for
// baselineSync.mode manual and its cluster can't hold it: the apply is
// accepted, but the sandbox follows its baselines.
func warnBaselineSyncNotEnforced(log io.Writer, sb *models.Sandbox) {
	st := baselineSyncStatus(sb)
	if st == nil || st.NotEnforced == nil {
		return
	}
	fmt.Fprintf(log, "Warning: baseline sync %s\n\n", st.NotEnforced.Message)
}

// loadRequest reads the sandbox to apply. Without --no-template the file is a
// template and its @{...} placeholders are expanded. With it, the file is a spec
// that has already been rendered, typically by --dry-run, and is decoded as it
// is: the template language has no escape for a literal @{, so rendering a
// rendered spec again would expand whatever @{ its values happen to contain.
func loadRequest(cfg *config.SandboxApply) (*models.Sandbox, error) {
	if !cfg.NoTemplate {
		return loadSandbox(cfg.Filename, cfg.TemplateVals, false /* forDelete */)
	}
	if len(cfg.TemplateVals) > 0 {
		return nil, errors.New("--set has nothing to bind with --no-template")
	}
	doc, err := clio.LoadYAML[any](cfg.Filename)
	if err != nil {
		return nil, err
	}
	return unstructuredToSandbox(*doc)
}

// writeRenderedSpec prints the rendered spec for --dry-run. YAML is the default
// because the output's job is to be read, diffed, and fed back to -f.
func writeRenderedSpec(cfg *config.SandboxApply, out io.Writer, req *models.Sandbox) error {
	doc, err := renderedDoc(req)
	if err != nil {
		return err
	}
	switch cfg.OutputFormat {
	case config.OutputFormatDefault, config.OutputFormatYAML:
		// Printed with the YAML library -f reads with, not print.RawYAML. -f
		// reads YAML 1.1, where an unquoted yes, on, No or 1e3 is a bool or a
		// number, and a YAML 1.2 printer leaves those strings unquoted, so the
		// output would fail to decode when passed back to -f.
		d, err := k8syaml.Marshal(doc)
		if err != nil {
			return err
		}
		_, err = out.Write(d)
		return err
	case config.OutputFormatJSON:
		return print.RawJSON(out, doc)
	default:
		return fmt.Errorf("unsupported output format: %q", cfg.OutputFormat)
	}
}

// renderedDoc is the sandbox as the API model holds it, which is what an apply
// would send apart from the fields apply fills in itself — a sandbox with local
// workloads or forwards also carries the spec.connection.devboxID that apply
// takes from the sandbox manager. Printing the decoded request rather than the
// document that was read means the output does not depend on how the file
// happened to spell things (a quoted port, a float the YAML reader made of an
// integer), and that anything the decoder would drop or refuse cannot appear in
// it.
//
// The model is taken back through JSON to plain values so it can be printed as
// YAML. Numbers are decoded as json.Number and restored to integers where they
// are integers, and the nulls the generated models emit for unset lists are
// dropped, since they say nothing and a reader would take them for settings.
func renderedDoc(req *models.Sandbox) (any, error) {
	d, err := json.Marshal(struct {
		Name string              `json:"name"`
		Spec *models.SandboxSpec `json:"spec"`
	}{req.Name, req.Spec})
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(d))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	return plainValues(doc), nil
}

func plainValues(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			if e == nil {
				delete(x, k)
				continue
			}
			x[k] = plainValues(e)
		}
		return x
	case []any:
		for i, e := range x {
			x[i] = plainValues(e)
		}
		return x
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n
		}
		if f, err := x.Float64(); err == nil {
			return f
		}
		return x.String()
	default:
		return v
	}
}

func writeOutput(cfg *config.SandboxApply, out io.Writer, resp *models.Sandbox) error {
	switch cfg.OutputFormat {
	case config.OutputFormatDefault:
		// Print info on how to access the sandbox.
		sbURL := cfg.SandboxDashboardURL(resp.Name)
		fmt.Fprintf(out, "\nDashboard page: %v\n\n", sbURL)

		if len(resp.Endpoints) > 0 {
			if err := printEndpointTable(out, resp.Endpoints); err != nil {
				return err
			}
		}
		return nil
	case config.OutputFormatJSON:
		return print.RawJSON(out, resp)
	case config.OutputFormatYAML:
		return print.RawYAML(out, resp)
	default:
		return fmt.Errorf("unsupported output format: %q", cfg.OutputFormat)
	}
}
