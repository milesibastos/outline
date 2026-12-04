package pgimport

import (
	"errors"
	"fmt"
	"io"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/spf13/cobra"

	"github.com/milesibastos/outline/pocketbase/internal/env"
	"github.com/milesibastos/outline/pocketbase/internal/files"
)

// NewCommand returns the import-postgres command, which runs an import into
// app's database.
func NewCommand(app core.App) *cobra.Command {
	opts := Options{
		FilesPrefix: files.ConfigFromEnv().KeyPrefix,
	}
	cmd := &cobra.Command{
		Use:   "import-postgres",
		Short: "Copies an Outline Postgres database into this PocketBase database",
		Long: `Copies an Outline Postgres database into this PocketBase database, which
must not hold Outline records yet, then verifies the copy. Stop Outline first,
or at least expect changes made during the import to be left out.`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// Read here rather than as the flag's default, which --help
			// would print, password included.
			if opts.DSN == "" {
				opts.DSN = env.Get("DATABASE_URL")
			}
			if opts.DSN == "" {
				return errors.New("set --dsn or DATABASE_URL")
			}
			if err := app.RunAllMigrations(); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			opts.Log = out
			r, err := Run(cmd.Context(), app, opts)
			if r != nil {
				r.Print(out)
			}
			if err != nil {
				return err
			}
			if len(r.Problems) > 0 {
				return fmt.Errorf("verification found %d problems", len(r.Problems))
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&opts.DSN, "dsn", "", "Outline's Postgres connection string (default $DATABASE_URL)")
	f.StringVar(&opts.FilesDir, "files-dir", "", "Outline's local file storage folder (FILE_STORAGE_LOCAL_ROOT_DIR) to copy; leave empty for S3")
	f.BoolVar(&opts.AllowMissingColumns, "allow-missing-columns", false, "import from a Postgres an older Outline migrated, leaving the collections it has no tables for empty and the fields it has no columns for at their defaults")
	f.StringVar(&opts.FilesPrefix, "files-prefix", opts.FilesPrefix, "folder for Outline's files in PocketBase's storage (default $FILE_STORAGE_PREFIX or \"outline\")")
	return cmd
}

// Print writes the report for a person to read.
func (r *Report) Print(w io.Writer) {
	fmt.Fprintf(w, "\n%-28s %12s %12s\n", "table", "postgres", "pocketbase")
	var source, target int64
	for _, t := range r.Tables {
		mark := ""
		if t.Source != t.Target {
			mark = "  MISMATCH"
		}
		fmt.Fprintf(w, "%-28s %12d %12d%s\n", t.Table, t.Source, t.Target, mark)
		source += t.Source
		target += t.Target
	}
	fmt.Fprintf(w, "%-28s %12d %12d\n\n", "total", source, target)
	fmt.Fprintf(w, "accounts: %d created, %d sign-ins linked, %d users linked\n", r.Accounts, r.ExternalAuths, r.LinkedUsers)
	if r.FilesCopied > 0 || len(r.MissingFiles) > 0 {
		fmt.Fprintf(w, "files: %d copied, %d attachments without a file\n", r.FilesCopied, len(r.MissingFiles))
		printList(w, "attachments without a file", r.MissingFiles)
	}
	printList(w, "warnings", r.Warnings)
	printList(w, "problems", r.Problems)
	switch {
	case !r.Verified:
		fmt.Fprintln(w, "verification did not finish")
	case len(r.Problems) == 0:
		fmt.Fprintln(w, "verification passed")
	}
}

func printList(w io.Writer, title string, items []string) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(w, "%s (%d):\n", title, len(items))
	for i, item := range items {
		if i == 50 {
			fmt.Fprintf(w, "  ... and %d more\n", len(items)-i)
			break
		}
		fmt.Fprintf(w, "  - %s\n", item)
	}
}
