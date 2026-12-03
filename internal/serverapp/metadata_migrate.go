package serverapp

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"

	"github.com/mingming-cn/filecloud/internal/cliconfig"
	"github.com/mingming-cn/filecloud/internal/storage"
)

type metadataMigrateReport struct {
	DryRun  bool             `json:"dry_run"`
	From    string           `json:"from"`
	To      string           `json:"to"`
	Backend string           `json:"backend"`
	Tables  map[string]int64 `json:"tables"`
}

func runMetadataMigrate(ctx context.Context, program string, args, prefix []string, stdout io.Writer) error {
	usage := fmt.Sprintf("usage: %s metadata migrate --data-dir PATH --to postgres [--dry-run] [--postgres-no-tls]", program)
	if len(args) == 0 || args[0] != "migrate" {
		return errors.New(usage)
	}
	// The flag package can echo invalid values verbatim, including a DSN
	// mistakenly supplied on the command line instead of in the DSN file.
	flags := cliconfig.NewFlagSet("metadata migrate", io.Discard)
	dataDir := flags.String("data-dir", "", "Filecloud data directory")
	to := flags.String("to", "", "Destination metadata backend")
	dryRun := flags.Bool("dry-run", false, "Check the source and destination without changing either")
	metadata := registerMetadataOptions(flags)
	if err := flags.Parse(slices.Concat(prefix, args[1:])); err != nil {
		if errors.Is(err, cliconfig.ErrConfig) {
			return err
		}
		if errors.Is(err, flag.ErrHelp) {
			_, err := fmt.Fprintln(stdout, usage)
			return err
		}
		return errors.New(usage)
	}
	if *dataDir == "" || *to != "postgres" || flags.NArg() != 0 {
		return errors.New(usage)
	}
	counts, err := storage.MigrateSQLiteToPostgresWithOptions(ctx, *dataDir, *dryRun, *metadata)
	if err != nil {
		return err
	}
	backend := "postgres"
	if *dryRun {
		backend = "sqlite"
	}
	return json.NewEncoder(stdout).Encode(metadataMigrateReport{
		DryRun: *dryRun, From: "sqlite", To: "postgres", Backend: backend, Tables: counts,
	})
}
