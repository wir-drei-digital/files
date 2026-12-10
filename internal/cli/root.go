package cli

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/wir-drei-digital/files/internal/config"
	"github.com/wir-drei-digital/files/internal/engine"
	"github.com/wir-drei-digital/files/internal/errs"
)

func (a *app) newRoot() *cobra.Command {
	root := &cobra.Command{
		Use:   "files",
		Short: "Pull, edit and push documents in a company's file storage, safely",
		Long: "Pull documents from a file storage (Nextcloud, kDrive, SharePoint) as local copies,\n" +
			"edit them, and push them back. files never overwrites a change a human saved:\n" +
			"every write carries a precondition on the version the copy was pulled from.\n\n" +
			"stdout carries only the result; errors are one line of JSON on stderr.\n" +
			"Exit codes: 0 success, 1 storage, network or file state, 2 invalid call or refused.\n\n" +
			"Run `files commands --json` for the machine-readable catalog.",
		RunE:          a.groupRunE,
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	root.CompletionOptions.DisableDefaultCmd = true
	pf := root.PersistentFlags()
	pf.String("account", "", "account to use (default: FILES_ACCOUNT, then default_account)")
	pf.Bool("json", false, "machine-readable output (schema_version 1)")
	// Errors cobra raises before a command runs (unknown command, wrong
	// number of arguments) are usage errors; after that, an untyped error
	// may follow a write and is rendered as server, unexpected.
	root.PersistentPreRun = func(*cobra.Command, []string) { a.started = true }
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return errs.New(errs.Usage, "").Msg("%s", err.Error())
	})
	root.AddCommand(
		a.versionCommand(), a.commandsCommand(), a.configCommand(), a.accountsCommand(),
		a.authCommand(), a.statusCommand(), a.infoCommand(), a.lsCommand(), a.searchCommand(),
		a.pullCommand(), a.pushCommand(), a.dropCommand(), a.mkdirCommand(), a.mvCommand(),
	)
	return root
}

func (a *app) groupRunE(cmd *cobra.Command, args []string) error {
	var subs []string
	for _, c := range cmd.Commands() {
		if c.IsAvailableCommand() {
			subs = append(subs, c.Name())
		}
	}
	return errs.New(errs.Usage, "").Msg("%s", a.t("cli.need_subcommand", cmd.CommandPath(), strings.Join(subs, ", ")))
}

func flagString(cmd *cobra.Command, name string) string {
	v, _ := cmd.Flags().GetString(name)
	return v
}
func flagBool(cmd *cobra.Command, name string) bool { v, _ := cmd.Flags().GetBool(name); return v }
func wantJSON(cmd *cobra.Command) bool              { return flagBool(cmd, "json") }

func (a *app) versionCommand() *cobra.Command {
	return &cobra.Command{
		Use: "version", Short: "Print the version", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if wantJSON(cmd) {
				return a.printJSON(map[string]any{"version": Version, "proxyonly": proxyOnlyBuild})
			}
			a.println("files %s", Version)
			return nil
		},
	}
}

func (a *app) commandsCommand() *cobra.Command {
	return &cobra.Command{
		Use: "commands", Short: "List every command (--json for the catalog)", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if wantJSON(cmd) {
				return a.printJSON(map[string]any{"commands": registry})
			}
			for _, s := range registry {
				a.println("%-14s %-12s %s", s.Command, s.Class, s.Summary)
			}
			return nil
		},
	}
}

// results prints per-file results and returns the exit code of the first
// failure (or nil).
func (a *app) results(cmd *cobra.Command, rs []engine.Result, extra map[string]any, abort error) error {
	if wantJSON(cmd) {
		doc := map[string]any{"results": rs}
		for k, v := range extra {
			doc[k] = v
		}
		if err := a.printJSON(doc); err != nil {
			return err
		}
	} else {
		for _, r := range rs {
			a.println("%s", a.resultLine(r))
		}
	}
	if abort != nil {
		return abort
	}
	for _, r := range rs {
		if r.Failed() {
			return exitCode(errs.New(r.Kind, r.Reason).ExitCode())
		}
	}
	return nil
}

func (a *app) resultLine(r engine.Result) string {
	var b strings.Builder
	if r.Failed() {
		fmt.Fprintf(&b, "%-16s %s", r.Kind, r.Path)
		msg := a.t("kind." + r.Kind)
		if r.Reason != "" {
			msg = a.t("reason." + r.Kind + "." + r.Reason)
		}
		fmt.Fprintf(&b, "\n  %s", msg)
	} else {
		fmt.Fprintf(&b, "%-16s %s", r.Result, r.Path)
		if r.State != "" {
			fmt.Fprintf(&b, " (%s)", r.State)
		}
	}
	if r.Side != "" {
		fmt.Fprintf(&b, "\n  side: %s", r.Side)
	}
	if r.WebURL != "" && (r.Result == "ok" || r.Kind != "") {
		fmt.Fprintf(&b, "\n  %s", r.WebURL)
	}
	return b.String()
}

func (a *app) statusCommand() *cobra.Command {
	c := &cobra.Command{
		Use: "status", Short: "What is modified, new, unknown or in conflict, per account", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			local := flagBool(cmd, "local")
			names := []string{flagString(cmd, "account")}
			if names[0] == "" && a.getenv("FILES_ACCOUNT") == "" {
				names = a.res.File.Names()
			}
			var all []*engine.Status
			for _, n := range names {
				acct, err := a.account(n, false)
				if err != nil {
					return err
				}
				st, err := acct.Status(cmd.Context(), !local, !(local && wantJSON(cmd)))
				if err != nil {
					return err
				}
				all = append(all, st)
			}
			if wantJSON(cmd) {
				return a.printJSON(map[string]any{"accounts": all})
			}
			for _, st := range all {
				a.println("%s (%s): %s", st.Account, st.Backend, st.Connection)
				a.println("  modified %d, new %d, conflicts %d, unknown %d, moved locally %d, other account %d",
					st.Modified, st.New, st.Conflicts, st.Unknown, st.MovedLocally, st.OtherAccount)
				if st.Behind != nil {
					a.println("  behind %d", *st.Behind)
				}
				keys := make([]string, 0, len(st.Paths))
				for k := range st.Paths {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					for _, p := range st.Paths[k] {
						a.println("  %-14s %s", k, p)
					}
				}
			}
			return nil
		},
	}
	c.Flags().Bool("local", false, "no network: count only what the copies show")
	return c
}

func (a *app) infoCommand() *cobra.Command {
	return &cobra.Command{
		Use: "info <path>", Short: "Size, change, editor, permissions and copy state of one item", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			acct, err := a.account(flagString(cmd, "account"), false)
			if err != nil {
				return err
			}
			in, err := acct.Info(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if wantJSON(cmd) {
				return a.printJSON(in)
			}
			a.println("%s (%s, %d bytes)", in.Path, in.Kind, in.Size)
			a.println("  modified  %s %s", in.Modified.Format(time.RFC3339), in.ModifiedBy)
			a.println("  writable  %v", in.Writable)
			if in.Editing != "" {
				a.println("  open      %s", in.Editing)
			}
			a.println("  copy      %s", in.Copy)
			if in.CheckedAt != nil {
				a.println("  checked   %s", in.CheckedAt.Format(time.RFC3339))
			}
			if in.LocalPath != "" {
				a.println("  local     %s", in.LocalPath)
			}
			if in.WebURL != "" {
				a.println("  %s", in.WebURL)
			}
			return nil
		},
	}
}

func (a *app) lsCommand() *cobra.Command {
	return &cobra.Command{
		Use: "ls [<folder>]", Short: "One level of a folder", Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			acct, err := a.account(flagString(cmd, "account"), false)
			if err != nil {
				return err
			}
			dir := ""
			if len(args) == 1 {
				dir = args[0]
			}
			es, err := acct.ListWithCopies(cmd.Context(), dir)
			if err != nil {
				return err
			}
			if wantJSON(cmd) {
				return a.printJSON(map[string]any{"entries": es})
			}
			for _, e := range es {
				name := e.Path
				if e.IsDir() {
					name += "/"
				}
				line := fmt.Sprintf("%-6s %10d  %s  %s", e.Kind, e.Size, e.Modified.Format("2006-01-02 15:04"), name)
				if e.Copy != "" {
					line += "  [" + e.Copy + "]"
				}
				a.println("%s", line)
			}
			return nil
		},
	}
}

func (a *app) searchCommand() *cobra.Command {
	c := &cobra.Command{
		Use: "search <text>", Short: "Search by name (or content), at most 50 hits", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			acct, err := a.account(flagString(cmd, "account"), false)
			if err != nil {
				return err
			}
			es, more, err := acct.Search(cmd.Context(), args[0], flagString(cmd, "in"), flagBool(cmd, "content"))
			if err != nil {
				return err
			}
			if wantJSON(cmd) {
				if err := a.printJSON(map[string]any{"entries": es, "incomplete": more}); err != nil {
					return err
				}
			} else {
				for _, e := range es {
					a.println("%s", e.Path)
				}
			}
			if more {
				return errs.New(errs.Incomplete, "")
			}
			return nil
		},
	}
	c.Flags().String("in", "", "search only below this folder")
	c.Flags().Bool("content", false, "search in content too, where the storage can")
	return c
}

func (a *app) pullCommand() *cobra.Command {
	c := &cobra.Command{
		Use: "pull <path>...", Short: "Fetch files or folders as local copies", Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			acct, err := a.account(flagString(cmd, "account"), true)
			if err != nil {
				return err
			}
			rep, err := acct.Pull(cmd.Context(), args, engine.PullMode{
				Side: flagBool(cmd, "side"), Theirs: flagBool(cmd, "theirs"), DryRun: flagBool(cmd, "dry-run"),
			})
			if rep == nil {
				return err
			}
			if !wantJSON(cmd) {
				if rep.DryRun {
					a.println("%d file(s), %d bytes", rep.Files, rep.Bytes)
				}
				a.println("copies: %s", rep.Root)
			}
			return a.results(cmd, rep.Results, map[string]any{"files": rep.Files, "bytes": rep.Bytes, "root": rep.Root, "dry_run": rep.DryRun}, err)
		},
	}
	c.Flags().Bool("side", false, "on conflict: put the storage's version next to the copy and make it the copy's base")
	c.Flags().Bool("theirs", false, "on conflict: make the storage's version the copy and put yours next to it")
	c.Flags().Bool("dry-run", false, "only count files and bytes")
	return c
}

func (a *app) pushCommand() *cobra.Command {
	c := &cobra.Command{
		Use: "push <path>...", Short: "Write modified copies back, only with a precondition", Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			acct, err := a.account(flagString(cmd, "account"), true)
			if err != nil {
				return err
			}
			rep, err := acct.Push(cmd.Context(), args, flagBool(cmd, "new"))
			if rep == nil {
				return err
			}
			if !wantJSON(cmd) && rep.SkippedNew > 0 {
				defer a.println("%s", a.t("cli.skipped_new", rep.SkippedNew))
			}
			return a.results(cmd, rep.Results, map[string]any{"skipped_new": rep.SkippedNew}, err)
		},
	}
	c.Flags().Bool("new", false, "also push new files found in the named folders")
	return c
}

func (a *app) dropCommand() *cobra.Command {
	return &cobra.Command{
		Use: "drop <path>...", Short: "Remove unchanged copies; changes nothing in the storage", Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			acct, err := a.account(flagString(cmd, "account"), true)
			if err != nil {
				return err
			}
			rep, err := acct.Drop(cmd.Context(), args)
			if err != nil {
				return err
			}
			return a.results(cmd, rep.Results, nil, nil)
		},
	}
}

func (a *app) mkdirCommand() *cobra.Command {
	c := &cobra.Command{
		Use: "mkdir <folder>", Short: "Create a folder, never over an existing one", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			acct, err := a.account(flagString(cmd, "account"), true)
			if err != nil {
				return err
			}
			res, err := acct.Mkdir(cmd.Context(), args[0], flagBool(cmd, "parents"))
			if err != nil {
				return err
			}
			if wantJSON(cmd) {
				return a.printJSON(res)
			}
			for _, p := range res.Created {
				a.println("created %s", p)
			}
			if res.WebURL != "" {
				a.println("  %s", res.WebURL)
			}
			return nil
		},
	}
	c.Flags().BoolP("parents", "p", false, "create missing parent folders")
	return c
}

func (a *app) mvCommand() *cobra.Command {
	c := &cobra.Command{
		Use:   "mv <source> <target>",
		Short: "Rename or move inside one top-level folder, never onto an existing item; copies move along",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			acct, err := a.account(flagString(cmd, "account"), true)
			if err != nil {
				return err
			}
			res, err := acct.Move(cmd.Context(), args[0], args[1], flagBool(cmd, "force"))
			if err != nil {
				return err
			}
			if wantJSON(cmd) {
				return a.printJSON(res)
			}
			a.println("moved %s -> %s", res.From, res.To)
			if res.WebURL != "" {
				a.println("  %s", res.WebURL)
			}
			return nil
		},
	}
	c.Flags().Bool("force", false, "confirm moving a folder (from v0.2.0)")
	return c
}

func (a *app) accountsCommand() *cobra.Command {
	return &cobra.Command{
		Use: "accounts", Short: "List configured accounts", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			type row struct {
				Name    string `json:"name"`
				Backend string `json:"backend"`
				Server  string `json:"server,omitempty"`
				Copies  string `json:"copies"`
				Default bool   `json:"default"`
			}
			var rows []row
			for _, n := range a.res.File.Names() {
				ac := a.res.File.Accounts[n]
				rows = append(rows, row{n, ac.Backend, ac.Server, a.res.CopiesRoot(n, ac), n == a.res.File.DefaultAccount})
			}
			if wantJSON(cmd) {
				return a.printJSON(map[string]any{"accounts": rows, "mode": a.res.Mode})
			}
			if len(rows) == 0 {
				a.println("%s", a.t("cli.no_accounts"))
			}
			for _, r := range rows {
				mark := " "
				if r.Default {
					mark = "*"
				}
				a.println("%s %-12s %-10s %s  %s", mark, r.Name, r.Backend, r.Server, r.Copies)
			}
			return nil
		},
	}
}

func (a *app) authCommand() *cobra.Command {
	c := &cobra.Command{Use: "auth", Short: "Sign-in state", RunE: a.groupRunE}
	c.AddCommand(&cobra.Command{
		Use: "status", Short: "Mode, account and connection state (no network)", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			type row struct {
				Account    string `json:"account"`
				Backend    string `json:"backend"`
				Mode       string `json:"mode"`
				Connection string `json:"connection"`
			}
			var rows []row
			for _, n := range a.res.File.Names() {
				acct, err := a.account(n, false)
				if err != nil {
					if errs.Is(err, errs.Usage) {
						rows = append(rows, row{n, a.res.File.Accounts[n].Backend, a.res.Mode, "unavailable"})
						continue
					}
					return err
				}
				rows = append(rows, row{n, acct.Backend, a.res.Mode, engine.LoadConnection(acct.Store, time.Now()).State})
			}
			if wantJSON(cmd) {
				return a.printJSON(map[string]any{"mode": a.res.Mode, "proxyonly": proxyOnlyBuild, "accounts": rows})
			}
			a.println("mode: %s", a.res.Mode)
			for _, r := range rows {
				a.println("  %-12s %-10s %s", r.Account, r.Backend, r.Connection)
			}
			return nil
		},
	})
	return c
}

func (a *app) configCommand() *cobra.Command {
	c := &cobra.Command{Use: "config", Short: "Read and change the config file", RunE: a.groupRunE}
	c.AddCommand(&cobra.Command{
		Use: "path", Short: "Print the config file path", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if wantJSON(cmd) {
				return a.printJSON(map[string]any{"path": a.res.Path})
			}
			a.println("%s", a.res.Path)
			return nil
		},
	})
	change := func(use, short string, n int, apply func(f *config.File, args []string) error) *cobra.Command {
		return &cobra.Command{
			Use: use, Short: short, Args: cobra.ExactArgs(n),
			RunE: func(cmd *cobra.Command, args []string) error {
				if a.res.Mode == config.ModeProxy {
					return errs.New(errs.Refused, "read_only").Msg("%s", a.t("cli.proxy_readonly"))
				}
				if err := apply(a.res.File, args); err != nil {
					return a.configErr(err)
				}
				return config.Save(a.res.Path, a.res.File)
			},
		}
	}
	c.AddCommand(
		change("set <key> <value>", "Set a config value (default_account, lang, account.<name>.<field>)", 2,
			func(f *config.File, args []string) error { return f.Set(args[0], args[1]) }),
		change("unset <key>", "Remove a config value or account.<name>", 1,
			func(f *config.File, args []string) error { return f.Unset(args[0]) }),
	)
	return c
}
