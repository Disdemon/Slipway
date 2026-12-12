package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"text/tabwriter"
	"time"
)

// dbCommand makes a database service, slip db create, or opens one to the
// internet, slip db public.
func dbCommand(c *client, args []string, stdout, stderr io.Writer) error {
	if len(args) > 0 && args[0] == "public" {
		return dbPublic(c, args[1:], stdout, stderr)
	}
	if len(args) == 0 || args[0] != "create" {
		return errors.New("usage: slip db create [--project P] [--environment E] [--engine postgres|mysql|mariadb|mongodb|redis] [--version V] [--backup hourly|daily|weekly] [--keep N] <name>")
	}
	fs := flag.NewFlagSet("db create", flag.ContinueOnError)
	fs.SetOutput(stderr)
	scope := addScopeFlags(fs)
	engine := fs.String("engine", "postgres", "postgres, mysql, mariadb, mongodb or redis")
	version := fs.String("version", "", "image tag, such as 17 or 8.4 (default the engine's)")
	backup := fs.String("backup", "", "back it up hourly, daily or weekly (needs backup storage)")
	keep := fs.Int("keep", 0, "scheduled backups to keep (default 7)")
	node := fs.String("node", "", "pin it to this node")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("db create needs exactly one name")
	}
	ref := scope.ref(fs.Arg(0))
	body := map[string]any{
		"name":        ref.name,
		"pinned_node": *node,
		"database":    map[string]any{"engine": *engine, "version": *version, "backup": *backup, "keep": *keep},
	}
	var svc struct {
		serviceView
		Database *struct {
			Engine  string `json:"engine"`
			Version string `json:"version"`
		} `json:"database"`
	}
	if err := c.do(http.MethodPut, ref.path(""), body, &svc); err != nil {
		return err
	}
	urlVar := "DATABASE_URL"
	switch svc.Database.Engine {
	case "redis":
		urlVar = "REDIS_URL"
	case "mongodb":
		urlVar = "MONGO_URL"
	}
	fmt.Fprintf(stdout, "Created %s %s database %s.\n", svc.Database.Engine, svc.Database.Version, ref)
	fmt.Fprintf(stdout, "Its passwords are generated secrets. Other services in %s connect with:\n", ref.envLabel())
	fmt.Fprintf(stdout, "  slip env set%s <service> %s='${{%s.%s}}'\n", ref.flags(), urlVar, ref.name, urlVar)
	return nil
}

func (r svcRef) envLabel() string {
	if r.production() {
		return r.project
	}
	return r.project + "/" + r.env
}

type backupView struct {
	Number     int        `json:"number"`
	Kind       string     `json:"kind"`
	Trigger    string     `json:"trigger"`
	Status     string     `json:"status"`
	Key        string     `json:"key"`
	RestoreOf  int        `json:"restore_of"`
	After      int        `json:"after"`
	Size       int64      `json:"size"`
	Message    string     `json:"message"`
	CreatedAt  time.Time  `json:"created_at"`
	FinishedAt *time.Time `json:"finished_at"`
}

const backupsUsage = `usage:
  slip backups [--project P] [--environment E] <name>       List a database's or a service's volume backups
  slip backups now [--project P] [--environment E] <name>   Back it up now
  slip backups restore [--yes] [...] <name> <number>         Replace its data with a backup
  slip backups download [...] <name> <number>                Print a link to download one
  slip backups schedule [...] [--every hourly|daily|weekly|off] [--keep N] [--stop] <name>
                                                             Back up a service's volumes on a schedule;
                                                             --stop stops it while they are copied
  slip backups storage                                       Show where backups go
  slip backups storage set --endpoint URL --bucket B --access-key K [--region R] [--prefix P] [--path-style]
                                                             Set it; the secret key is read from standard input
  slip backups storage rm                                    Forget it (the backups stay in the bucket)`

func backupsCommand(c *client, args []string, stdout, stderr io.Writer) error {
	sub := ""
	if len(args) > 0 {
		switch args[0] {
		case "now", "restore", "download", "storage", "schedule", "help":
			sub, args = args[0], args[1:]
		}
	}
	if sub == "help" {
		fmt.Fprintln(stdout, backupsUsage)
		return nil
	}
	if sub == "storage" {
		return backupStorage(c, args, stdout, stderr)
	}
	if sub == "schedule" {
		return volumeBackupSchedule(c, args, stdout, stderr)
	}
	fs := flag.NewFlagSet("backups "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	scope := addScopeFlags(fs)
	yes := fs.Bool("yes", false, "restore without asking (it replaces the database's data)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	want := 1
	if sub == "restore" || sub == "download" {
		want = 2
	}
	if fs.NArg() != want {
		return errors.New(backupsUsage)
	}
	ref := scope.ref(fs.Arg(0))
	number := 0
	if want == 2 {
		if _, err := fmt.Sscanf(strings.TrimPrefix(fs.Arg(1), "#"), "%d", &number); err != nil || number < 1 {
			return fmt.Errorf("%q is not a backup number", fs.Arg(1))
		}
	}
	switch sub {
	case "now":
		var b backupView
		if err := c.do(http.MethodPost, ref.path("/backups"), nil, &b); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Backup #%d of %s is queued. Follow it with: slip backups%s %s\n", b.Number, ref, ref.flags(), ref.name)
		return nil
	case "restore":
		if !*yes {
			return fmt.Errorf("restoring #%d replaces the data of %s; run again with --yes to go ahead", number, ref)
		}
		var b backupView
		if err := c.do(http.MethodPost, ref.path(fmt.Sprintf("/backups/%d/restore", number)), nil, &b); err != nil {
			return err
		}
		if b.After > 0 {
			fmt.Fprintf(stdout, "Restore #%d of backup #%d into %s is queued. Its volumes are backed up first, as #%d,\n"+
				"so this can be undone; the service is stopped while they are replaced.\n", b.Number, number, ref, b.After)
			return nil
		}
		fmt.Fprintf(stdout, "Restore #%d of backup #%d into %s is queued.\n", b.Number, number, ref)
		return nil
	case "download":
		var d struct {
			URL string `json:"url"`
		}
		if err := c.do(http.MethodGet, ref.path(fmt.Sprintf("/backups/%d/download", number)), nil, &d); err != nil {
			return err
		}
		fmt.Fprintln(stdout, d.URL)
		return nil
	}
	var resp struct {
		Backups []backupView `json:"backups"`
	}
	if err := c.do(http.MethodGet, ref.path("/backups"), nil, &resp); err != nil {
		return err
	}
	if len(resp.Backups) == 0 {
		fmt.Fprintf(stdout, "No backups yet. Make one with: slip backups now%s %s\n", ref.flags(), ref.name)
		return nil
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NUMBER\tKIND\tSTATUS\tTRIGGER\tSIZE\tCREATED\tNOTE")
	for _, b := range resp.Backups {
		size, note := "-", b.Message
		if b.Size > 0 {
			size = humanSize(b.Size)
		}
		if b.Kind == "restore" {
			note = strings.TrimSpace(fmt.Sprintf("of #%d %s", b.RestoreOf, b.Message))
		}
		if b.Trigger == "before-restore" {
			note = strings.TrimSpace("what was there before #" + fmt.Sprint(b.Number+1) + " " + b.Message)
		}
		fmt.Fprintf(tw, "#%d\t%s\t%s\t%s\t%s\t%s\t%s\n", b.Number, b.Kind, b.Status, b.Trigger, size,
			b.CreatedAt.Local().Format(time.DateTime), note)
	}
	return tw.Flush()
}

// volumeBackupSchedule sets how a service's volumes are backed up.
func volumeBackupSchedule(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("backups schedule", flag.ContinueOnError)
	fs.SetOutput(stderr)
	scope := addScopeFlags(fs)
	every := fs.String("every", "", "hourly, daily, weekly, or off for only when asked")
	keep := fs.Int("keep", 0, "scheduled backups to keep (default 7)")
	stop := fs.Bool("stop", false, "stop the service while its volumes are copied, for files such as SQLite databases")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 || *every == "" {
		return errors.New("usage: slip backups schedule [--project P] [--environment E] --every hourly|daily|weekly|off [--keep N] [--stop] <name>")
	}
	ref := scope.ref(fs.Arg(0))
	schedule := *every
	if schedule == "off" {
		schedule = ""
	}
	var svc struct {
		VolumeBackup *struct {
			Schedule string `json:"schedule"`
			Keep     int    `json:"keep"`
			Stop     bool   `json:"stop"`
		} `json:"volume_backup"`
	}
	if err := c.do(http.MethodPut, ref.path("/volume-backup"), map[string]any{"schedule": schedule, "keep": *keep, "stop": *stop}, &svc); err != nil {
		return err
	}
	v := svc.VolumeBackup
	switch {
	case v == nil || v.Schedule == "":
		fmt.Fprintf(stdout, "%s's volumes are backed up only when asked: slip backups now%s %s\n", ref, ref.flags(), ref.name)
	default:
		fmt.Fprintf(stdout, "%s's volumes are backed up %s, keeping the last %d.\n", ref, v.Schedule, v.Keep)
	}
	if v != nil && v.Stop {
		fmt.Fprintln(stdout, "It is stopped while they are copied, then started again.")
	}
	return nil
}

// humanSize is a size such as 2.0 KiB.
func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit && exp < 4; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTP"[exp])
}

func backupStorage(c *client, args []string, stdout, stderr io.Writer) error {
	switch {
	case len(args) == 1 && args[0] == "rm":
		if err := c.do(http.MethodDelete, "/api/v1/backup-storage", nil, nil); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "Backup storage removed. The backups already made stay in the bucket.")
		return nil
	case len(args) > 0 && args[0] == "set":
		fs := flag.NewFlagSet("backups storage set", flag.ContinueOnError)
		fs.SetOutput(stderr)
		endpoint := fs.String("endpoint", "", "the storage's URL, such as https://s3.us-east-1.amazonaws.com")
		region := fs.String("region", "", "region (default us-east-1)")
		bucket := fs.String("bucket", "", "bucket name")
		prefix := fs.String("prefix", "", "folder in the bucket, such as slipway/")
		pathStyle := fs.Bool("path-style", false, "put the bucket in the path, as MinIO needs")
		accessKey := fs.String("access-key", "", "access key ID")
		keep := fs.Bool("keep-secret", false, "keep the secret key already set instead of reading one")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		secret := ""
		if !*keep {
			raw, err := io.ReadAll(io.LimitReader(stdin, 4<<10))
			if err != nil {
				return err
			}
			if secret = strings.TrimSpace(string(raw)); secret == "" {
				return errors.New("give the secret key on standard input, such as: echo $S3_SECRET | slip backups storage set ...")
			}
		}
		body := map[string]any{"endpoint": *endpoint, "region": *region, "bucket": *bucket, "prefix": *prefix,
			"path_style": *pathStyle, "access_key": *accessKey, "secret_key": secret}
		if err := c.do(http.MethodPut, "/api/v1/backup-storage", body, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Backups go to %s in %s. Slipway wrote to it and removed what it wrote.\n", *bucket, *endpoint)
		return nil
	case len(args) != 0:
		return errors.New(backupsUsage)
	}
	var v struct {
		Configured bool   `json:"configured"`
		Endpoint   string `json:"endpoint"`
		Region     string `json:"region"`
		Bucket     string `json:"bucket"`
		Prefix     string `json:"prefix"`
		AccessKey  string `json:"access_key"`
	}
	if err := c.do(http.MethodGet, "/api/v1/backup-storage", nil, &v); err != nil {
		return err
	}
	if !v.Configured {
		fmt.Fprintln(stdout, "No backup storage is set. Set an S3-compatible bucket with: slip backups storage set")
		return nil
	}
	fmt.Fprintf(stdout, "Endpoint:    %s (%s)\nBucket:      %s/%s\nAccess key:  %s\n", v.Endpoint, v.Region, v.Bucket, v.Prefix, v.AccessKey)
	return nil
}
