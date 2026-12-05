package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"

	"github.com/praveshphp/ulmetry/internal/backup"
	"github.com/praveshphp/ulmetry/internal/store/logstore"
	"github.com/praveshphp/ulmetry/internal/store/metricstore"
	"github.com/praveshphp/ulmetry/internal/store/tracestore"
)

// cmdBackup backs up a data folder that no server is using. A running
// server holds locks on its stores; it backs itself up (-backup-dir, or
// "Back up now" on the Server page).
func cmdBackup(args []string) error {
	fs := flag.NewFlagSet("backup", flag.ExitOnError)
	data := dataFlag(fs)
	out := fs.String("out", "./backups", "folder to write the backup file into")
	fs.Parse(args)

	if _, err := os.Stat(*data); err != nil {
		return fmt.Errorf("data folder %s: %w", *data, err)
	}
	log := slog.New(slog.DiscardHandler)
	sql, err := openStore(*data)
	if err != nil {
		return err
	}
	defer sql.Close()
	metrics := metricstore.New(*data, metricstore.Options{}, log)
	defer metrics.Close()
	logs := logstore.NewManager(*data, logstore.Options{}, log)
	defer logs.Close()
	traces := tracestore.NewManager(*data, tracestore.Options{}, log)
	defer traces.Close()

	info, err := backup.Create(context.Background(), backup.Sources{DataDir: *data, SQL: sql, Metrics: metrics, Logs: logs, Traces: traces}, *out)
	if err != nil {
		return fmt.Errorf("%w\n(if the server is running, stop it first, or let it back itself up with -backup-dir)", err)
	}
	fmt.Printf("Backup written: %s (%s)\n", info.Name, humanBytes(info.Size))
	fmt.Println("It contains the secret key and all data: store it somewhere safe.")
	return nil
}

func cmdRestore(args []string) error {
	fs := flag.NewFlagSet("restore", flag.ExitOnError)
	in := fs.String("in", "", "backup file (.tar.zst)")
	data := fs.String("data", "", "new, empty data folder to restore into")
	fs.Parse(args)
	if *in == "" || *data == "" {
		return errors.New("both -in and -data are required")
	}
	man, err := backup.Restore(*in, *data)
	if err != nil {
		return err
	}
	fmt.Printf("Restored backup from %s (server %s, %d orgs) into %s.\n", man.Created.Format("2006-01-02 15:04 MST"), man.Version, len(man.Orgs), *data)
	fmt.Printf("Start it with: ulm-server serve -data %s\n", *data)
	return nil
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
