package config

import (
	"time"

	"github.com/spf13/cobra"
)

type Sandbox struct {
	*API
}

type SandboxApply struct {
	*Sandbox

	// Flags
	Filename     string
	Wait         bool
	WaitTimeout  time.Duration
	TemplateVals TemplateVals
	DryRun       DryRunMode
	NoTemplate   bool
}

func (c *SandboxApply) AddFlags(cmd *cobra.Command) {
	cmd.Flags().StringVarP(&c.Filename, "filename", "f", "", "YAML or JSON file containing the sandbox creation request")
	cmd.Flags().BoolVar(&c.Wait, "wait", true, "wait for the sandbox status to be Ready before returning")
	cmd.Flags().DurationVar(&c.WaitTimeout, "wait-timeout", 3*time.Minute, "timeout when waiting for the sandbox to be Ready")
	cmd.MarkFlagRequired("filename")
	cmd.Flags().Var(&c.TemplateVals, "set", "--set var=val")

	c.DryRun = DryRunNone
	cmd.Flags().Var(&c.DryRun, "dry-run", "print the rendered sandbox spec instead of applying it: \"client\" renders and validates locally; apply its output with --no-template")
	// Hidden while the interface settles: the sandbox GitHub Action depends on
	// --dry-run=client, and --dry-run=server is still to come (ENG-1203).
	cmd.Flags().MarkHidden("dry-run")
	cmd.Flags().BoolVar(&c.NoTemplate, "no-template", false, "read -f as a finished spec: no @{...} substitution; this is how to apply the output of --dry-run=client")
	// Hidden for the same reason: it exists so that a spec --dry-run has already
	// rendered can be applied as it is, and it is the only safe way to do so.
	// Rendering such a spec again would expand any @{ a substituted value
	// happened to contain, and @{embed: path} reads a file, so a value taken
	// from untrusted input must not be handed back to the template language.
	cmd.Flags().MarkHidden("no-template")
}

type SandboxDelete struct {
	*Sandbox

	// Flags
	Filename     string
	Wait         bool
	WaitTimeout  time.Duration
	TemplateVals TemplateVals
	Force        bool
}

func (c *SandboxDelete) AddFlags(cmd *cobra.Command) {
	cmd.Flags().StringVarP(&c.Filename, "filename", "f", "", "optional YAML or JSON file containing the original sandbox creation request")
	cmd.Flags().BoolVar(&c.Wait, "wait", true, "wait for the sandbox to finish terminating before returning")
	cmd.Flags().DurationVar(&c.WaitTimeout, "wait-timeout", 5*time.Minute, "timeout when waiting for the sandbox to finish terminating")
	cmd.Flags().BoolVar(&c.Force, "force", false, "force delete the sandbox, removing resources without deprovisioning them")
	cmd.Flags().Var(&c.TemplateVals, "set", "--set var=val")
}

type SandboxSync struct {
	*Sandbox

	// Flags
	Wait        bool
	WaitTimeout time.Duration
	Force       bool
}

func (c *SandboxSync) AddFlags(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&c.Wait, "wait", true, "wait for the sandbox to hold at the synced baselines and be Ready before returning")
	cmd.Flags().DurationVar(&c.WaitTimeout, "wait-timeout", 3*time.Minute, "timeout when waiting for the sync to finish")
	cmd.Flags().BoolVar(&c.Force, "force", false, "sync even when the sandbox reports that a sync would fail")
}

type SandboxGet struct {
	*Sandbox
}

type SandboxList struct {
	*Sandbox
}

type SandboxGetFiles struct {
	*Sandbox
	Local     string
	Container string
	OutputDir string
	NoClobber bool
}

func (c *SandboxGetFiles) AddFlags(cmd *cobra.Command) {
	cmd.Flags().StringVarP(&c.Local, "local", "l", "", "local workload name, defaults to the first local workload in the sandbox")
	cmd.Flags().StringVarP(&c.Container, "container", "c", "", "container name, defaults to the first container in the local workload")
	cmd.Flags().BoolVar(&c.NoClobber, "no-clobber", false, "do not overwrite files")
	cmd.Flags().StringVarP(&c.OutputDir, "output-dir", "d", "", "output directory")
}

type SandboxCleanFiles struct {
	*Sandbox
}

type SandboxGetEnv struct {
	*Sandbox
	Local      string
	Container  string
	ShowSource bool
}

func (c *SandboxGetEnv) AddFlags(cmd *cobra.Command) {
	cmd.Flags().StringVarP(&c.Local, "local", "l", "", "local workload name, defaults to the first local workload in the sandbox")
	cmd.Flags().StringVarP(&c.Container, "container", "c", "", "container name, defaults to the first container in the local workload")
	cmd.Flags().BoolVarP(&c.ShowSource, "show-source", "s", false, "show source in comments")
}
