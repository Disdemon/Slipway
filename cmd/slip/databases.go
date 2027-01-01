package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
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
	if len(args) > 0 {
		switch args[0] {
		case "password", "login", "upgrade", "pool":
			return dbCare(c, args, stdout, stderr)
		case "left":
			return dbLeft(c, args[1:], stdout, stderr)
		}
	}
	if len(args) == 0 || args[0] != "create" {
		return errors.New("usage: slip db create [--project P] [--environment E] [--engine postgres|mysql|mariadb|mongodb|redis|garage] [--version V] [--backup hourly|daily|weekly] [--keep N] <name>\n       slip db public [on|off] <name>\n       slip db left [use] [--as NAME] [--node NODE] [<name>]\n" + strings.TrimSuffix(strings.Replace(dbCareUsage, "Usage:", "      ", 1), " Flags:\n"))
	}
	fs := flag.NewFlagSet("db create", flag.ContinueOnError)
	fs.SetOutput(stderr)
	scope := addScopeFlags(fs)
	engine := fs.String("engine", "postgres", "postgres, mysql, mariadb, mongodb, redis, or garage for file storage")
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
	vars := []string{"DATABASE_URL"}
	what := svc.Database.Engine + " " + svc.Database.Version + " database"
	switch svc.Database.Engine {
	case "redis":
		vars[0] = "REDIS_URL"
	case "mongodb":
		vars[0] = "MONGO_URL"
	case "garage":
		// The names S3 libraries read by themselves.
		vars = []string{"AWS_ENDPOINT_URL_S3", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_REGION", "S3_BUCKET"}
		what = "file storage"
	}
	fmt.Fprintf(stdout, "Created %s %s.\n", what, ref)
	fmt.Fprintf(stdout, "Its passwords are generated secrets. Other services in %s connect with:\n", ref.envLabel())
	fmt.Fprintf(stdout, "  slip env set%s <service>", ref.flags())
	for _, v := range vars {
		fmt.Fprintf(stdout, " %s='${{%s.%s}}'", v, ref.name, v)
	}
	fmt.Fprintln(stdout)
	// It begins empty, which may not be what somebody hoped for.
	if left, err := leftDatabases(c, ref); err == nil && slices.ContainsFunc(left, func(l leftDatabase) bool { return l.Name == ref.name }) {
		fmt.Fprintf(stdout, "It is empty. The data of the %s that was deleted is still there; to have it back beside this one:\n  slip db left use%s --as %s-old %s\n",
			ref.name, ref.flags(), ref.name, ref.name)
	}
	return nil
}

type leftDatabase struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Database struct {
		Engine  string `json:"engine"`
		Version string `json:"version"`
	} `json:"database"`
	NodeID    string    `json:"node_id"`
	DeletedAt time.Time `json:"deleted_at"`
}

func leftDatabases(c *client, ref svcRef) ([]leftDatabase, error) {
	var resp struct {
		Databases []leftDatabase `json:"databases"`
	}
	err := c.do(http.MethodGet, leftPath(ref, ""), nil, &resp)
	return resp.Databases, err
}

func leftPath(ref svcRef, id string) string {
	path := "/api/v1/projects/" + url.PathEscape(ref.project) + "/left-databases"
	if id != "" {
		path += "/" + url.PathEscape(id)
	}
	if !ref.production() {
		path += "?environment=" + url.QueryEscape(ref.env)
	}
	return path
}

// dbLeft lists the deleted databases whose files are still on a server, slip
// db left, or makes a database on those files, slip db left use.
func dbLeft(c *client, args []string, stdout, stderr io.Writer) error {
	use := len(args) > 0 && args[0] == "use"
	if use {
		args = args[1:]
	}
	fs := flag.NewFlagSet("db left", flag.ContinueOnError)
	fs.SetOutput(stderr)
	scope := addScopeFlags(fs)
	as := fs.String("as", "", "what to call it (default the name it had)")
	node := fs.String("node", "", "the server with the files, if it was removed from Slipway and joined again")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if use != (fs.NArg() == 1) {
		return errors.New("usage: slip db left, or slip db left use [--as NAME] [--node NODE] <name>")
	}
	ref := scope.ref(fs.Arg(0))
	list, err := leftDatabases(c, ref)
	if err != nil {
		return err
	}
	if !use {
		if len(list) == 0 {
			fmt.Fprintln(stdout, "No deleted database has left files.")
			return nil
		}
		tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tNAME\tDATABASE\tSERVER\tDELETED")
		for _, l := range list {
			server := l.NodeID
			if server == "" {
				server = "removed"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s %s\t%s\t%s\n", l.ID, l.Name, l.Database.Engine, l.Database.Version, server, l.DeletedAt.Local().Format("2006-01-02 15:04"))
		}
		return tw.Flush()
	}
	// The newest first: that is the one a name means.
	i := slices.IndexFunc(list, func(l leftDatabase) bool { return l.ID == fs.Arg(0) || l.Name == fs.Arg(0) })
	if i < 0 {
		return fmt.Errorf("no deleted database %s has left files; slip db left lists them", fs.Arg(0))
	}
	var svc serviceView
	if err := c.do(http.MethodPost, leftPath(ref, list[i].ID), map[string]string{"name": *as, "node": *node}, &svc); err != nil {
		return err
	}
	name := *as
	if name == "" {
		name = list[i].Name
	}
	fmt.Fprintf(stdout, "%s starts on the files and with the passwords of the %s that was deleted on %s.\n", name, list[i].Name, list[i].DeletedAt.Local().Format("2006-01-02"))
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
	Format     string     `json:"format"`
	Added      int64      `json:"added"`
	Message    string     `json:"message"`
	Databases  []string   `json:"databases"`
	CreatedAt  time.Time  `json:"created_at"`
	FinishedAt *time.Time `json:"finished_at"`
}

const backupsUsage = `usage:
  slip backups [--project P] [--environment E] <name>       List a database's or a service's volume backups
  slip backups now [--project P] [--environment E] <name>   Back it up now
  slip backups restore [--yes] [...] <name> <number>         Replace its data with a backup
  slip backups download [...] <name> <number>                Print a link to download one; an encrypted
                                                             volume backup is saved here as a .tar.gz
  slip backups schedule [...] [--every hourly|daily|weekly|off] [--keep N] [--stop] <name>
                                                             Back up a service's volumes on a schedule;
                                                             --stop stops it while they are copied
  slip backups storage                                       Show where backups go
  slip backups storage set --endpoint URL --bucket B --access-key K [--region R] [--prefix P] [--path-style]
                                                             Set it; the secret key is read from standard input
  slip backups storage rm                                    Forget it (the backups stay in the bucket)
  slip backups repositories                                  List where encrypted volume backups are kept
  slip backups password <id>                                 Show the password that opens one with restic`

func backupsCommand(c *client, args []string, stdout, stderr io.Writer) error {
	sub := ""
	if len(args) > 0 {
		switch args[0] {
		case "now", "restore", "download", "storage", "schedule", "repositories", "password", "help":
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
	if sub == "repositories" || sub == "password" {
		return backupRepositories(c, sub, args, stdout)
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
		var list struct {
			Backups []backupView `json:"backups"`
		}
		if err := c.do(http.MethodGet, ref.path("/backups"), nil, &list); err != nil {
			return err
		}
		if slices.ContainsFunc(list.Backups, func(b backupView) bool { return b.Number == number && b.Format == "restic" }) {
			return saveBackup(c, ref, number, stdout)
		}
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
		if b.Format == "restic" && b.Status == "succeeded" {
			size += " (" + humanSize(b.Added) + " added)"
		}
		if b.Kind == "backup" && len(b.Databases) > 1 {
			note = strings.TrimSpace(fmt.Sprintf("%d databases: %s. %s", len(b.Databases), strings.Join(b.Databases, ", "), b.Message))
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

// saveBackup writes an encrypted volume backup, which has no link, to a file
// in this folder.
func saveBackup(c *client, ref svcRef, number int, stdout io.Writer) error {
	file := fmt.Sprintf("%s-backup-%d.tar.gz", ref.name, number)
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	long := *c
	// The server makes the archive as it sends it.
	long.http = &http.Client{Timeout: 31 * time.Minute, Transport: c.http.Transport}
	err = long.do(http.MethodGet, ref.path(fmt.Sprintf("/backups/%d/download", number)), nil, io.Writer(f))
	if err = errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(file)
		return err
	}
	fmt.Fprintf(stdout, "Saved to %s\n", file)
	return nil
}

func backupRepositories(c *client, sub string, args []string, stdout io.Writer) error {
	if sub == "password" {
		if len(args) != 1 {
			return errors.New(backupsUsage)
		}
		var p struct {
			Password string `json:"password"`
		}
		if err := c.do(http.MethodGet, "/api/v1/backup-repositories/"+url.PathEscape(args[0])+"/password", nil, &p); err != nil {
			return err
		}
		fmt.Fprintln(stdout, p.Password)
		return nil
	}
	var resp struct {
		Repositories []struct {
			ID          string `json:"id"`
			Project     string `json:"project"`
			Environment string `json:"environment"`
			Service     string `json:"service"`
			Address     string `json:"address"`
		} `json:"repositories"`
	}
	if err := c.do(http.MethodGet, "/api/v1/backup-repositories", nil, &resp); err != nil {
		return err
	}
	if len(resp.Repositories) == 0 {
		fmt.Fprintln(stdout, "No volume backups have been made with restic yet.")
		return nil
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSERVICE\tREPOSITORY")
	for _, r := range resp.Repositories {
		fmt.Fprintf(tw, "%s\t%s/%s/%s\t%s\n", r.ID, r.Project, r.Environment, r.Service, r.Address)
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
