package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Barben360/backsight/internal/buildinfo"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/okfexport"
	"github.com/Barben360/backsight/internal/output"
)

// exportTimeout bounds one listing call: 1,000 memories, on a slow server.
const exportTimeout = time.Minute

type exportResult struct {
	Path    string `json:"path"`
	Planned bool   `json:"planned,omitempty"`
	okfexport.Report
	// OtherReaders: who else can read the folder, on a disk that keeps no
	// permissions; nil when ReadersUnknown.
	OtherReaders   []string `json:"other_readers,omitempty"`
	ReadersUnknown bool     `json:"readers_unknown,omitempty"`
}

// newExportCmd is `export <folder> [--project P]… [--plan]` (decision
// 0101): the memory as Markdown files, read-only on the server.
func newExportCmd(e *env) *cobra.Command {
	var projects []string
	var plan bool
	cmd := &cobra.Command{
		Use:   "export <folder>",
		Short: "Write the memory as Markdown files you can read: each observation with its sources and dates, and the pages, per project",
		Long: "Writes the memory into a new or empty folder, as Markdown files in the Open Knowledge Format: each observation with its source facts and their dates, and the pages, one folder per project. " +
			"It only reads the server and calls no model. The files are in clear.",
		Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			progress := func(s string) { _, _ = io.WriteString(e.stderr, s+"\n") }
			if e.json {
				progress = func(string) {}
			}
			res, err := runExport(cmd.Context(), args[0], projects, plan, progress)
			if err != nil {
				return err
			}
			return e.emit("export", res, func() string { return exportText(res) })
		},
	}
	cmd.Flags().StringArrayVar(&projects, "project", nil, "export this project only (repeatable; \"transverse\" for the memory every project shares)")
	cmd.Flags().BoolVar(&plan, "plan", false, "read the memory and show what would be written, writing nothing")
	return cmd
}

func runExport(ctx context.Context, folder string, projects []string, plan bool, progress func(string)) (exportResult, error) {
	target, err := filepath.Abs(expandHome(folder))
	if err != nil {
		return exportResult{}, blocked(err)
	}
	if err := okfexport.CheckTarget(target); err != nil {
		return exportResult{}, exportError(ctx, err)
	}
	if err := maintenanceRefusal(); err != nil {
		return exportResult{}, err
	}
	cfg, sec, err := loadServerConfig()
	if err != nil {
		return exportResult{}, err
	}
	cl, err := hindsight.NewReadOnly(cfg.Server.URL, sec.APIKey, cfg.Server.Bank, exportTimeout)
	if err != nil {
		return exportResult{}, blocked(err)
	}
	bank, err := okfexport.Read(ctx, cl, progress)
	if err != nil {
		return exportResult{}, exportError(ctx, err)
	}
	opt := okfexport.Options{Transverse: cfg.Projects.Transverse}
	for _, p := range projects {
		if canonicalProject(cfg, p) == canonicalProject(cfg, TransverseKeyword) {
			opt.Pool = true
		} else {
			opt.Projects = append(opt.Projects, p)
		}
	}
	x, err := okfexport.New(ctx, bank, opt, progress)
	if err != nil {
		return exportResult{}, exportError(ctx, err)
	}
	res := exportResult{Path: target, Planned: plan}
	if !plan {
		progress("writing " + target)
		if err := x.Write(ctx, target, now(), buildinfo.Version); err != nil {
			return exportResult{}, exportError(ctx, err)
		}
		who, err := otherReaders(target)
		res.OtherReaders, res.ReadersUnknown = who, err != nil
	}
	res.Report = x.Report
	return res, nil
}

// exportError is err with the command's exit code. In every case nothing
// is left under the folder's name.
func exportError(ctx context.Context, err error) error {
	var unknown okfexport.UnknownProjectError
	switch {
	case ctx.Err() != nil:
		return &output.Error{Code: output.Blocked, Message: "interrupted: no export was written (" + err.Error() + ")"}
	case errors.As(err, &unknown):
		return &output.Error{Code: output.Usage, Message: err.Error() + ": backsight projects lists them"}
	case errors.Is(err, okfexport.ErrTarget):
		return &output.Error{Code: output.Usage, Message: err.Error()}
	case errors.Is(err, okfexport.ErrMoving):
		return &output.Error{Code: output.Blocked, Message: err.Error() + ": no export was written; run it again when the server is done with what was just sent (`backsight stats pipeline` shows its queue)"}
	}
	return blocked(fmt.Errorf("no export was written: %w", err))
}

func exportText(r exportResult) string {
	var b strings.Builder
	verb := "exported"
	if r.Planned {
		verb = "would export"
	}
	fmt.Fprintf(&b, "%s %d observations and %d pages to %s\n", verb, r.Observations, r.Pages, r.Path)
	for _, g := range r.Groups {
		name := g.Project
		switch {
		case name != "":
		case strings.HasPrefix(g.Dir, "several"):
			name = "(several projects)"
		default:
			name = "(no project)"
		}
		fmt.Fprintf(&b, "  %-30s %6d observations  %3d pages  %s\n", safeProject(name), g.Observations, g.Pages, g.Dir)
	}
	if len(r.Groups) == 0 {
		b.WriteString("The memory on this server is empty: no observation, no fact, no page.\n")
	}
	if r.FactsLeftOut > 0 {
		fmt.Fprintf(&b, "left out: %d facts (no observation of this export is drawn from them)\n", r.FactsLeftOut)
	}
	if r.PagesBlank > 0 {
		fmt.Fprintf(&b, "left out: %d pages the server has not written yet\n", r.PagesBlank)
	}
	if r.SourcesGone > 0 {
		fmt.Fprintf(&b, "%d sources are no longer on the server (forgotten or deleted): only their id is given\n", r.SourcesGone)
	}
	if r.SourcesElsewhere > 0 {
		fmt.Fprintf(&b, "%d sources belong to another project than their observation: only their id and dates are given\n", r.SourcesElsewhere)
	}
	if r.WithoutSources > 0 {
		fmt.Fprintf(&b, "%d observations have no source on the server\n", r.WithoutSources)
	}
	if r.Masked > 0 {
		fmt.Fprintf(&b, "%d memories or pages held what looks like a secret, masked in the files: backsight memory scan lists the memories and the briefing pages whose text holds one\n", r.Masked)
	}
	if r.Planned {
		b.WriteString("nothing was written\n")
	} else {
		who := "Only you can read them where they are."
		switch {
		case r.ReadersUnknown:
			who = "Who can read them there could not be checked."
		case len(r.OtherReaders) > 0:
			who = "On this disk they can also be read by: " + strings.Join(r.OtherReaders, ", ") + "."
		}
		b.WriteString("These files hold your memory in clear. " + who + " Mind where you copy, sync or push them.\n")
	}
	return b.String()
}
