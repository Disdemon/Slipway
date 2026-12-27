package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"
)

type metricPoint struct {
	At          time.Time `json:"at"`
	CPU         float64   `json:"cpu"`
	MemoryUsed  int64     `json:"memory_used"`
	MemoryTotal int64     `json:"memory_total"`
	DiskUsed    int64     `json:"disk_used"`
	DiskTotal   int64     `json:"disk_total"`
	NetRx       int64     `json:"net_rx"`
	NetTx       int64     `json:"net_tx"`
	Restarts    int       `json:"restarts"`
}

// metricsCommand prints a service's or server's resource use: slip metrics.
func metricsCommand(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("metrics", flag.ContinueOnError)
	fs.SetOutput(stderr)
	scope := addScopeFlags(fs)
	node := fs.String("node", "", "show this server instead of a service")
	rng := fs.String("range", "1h", "how far back: 1h, 6h, 24h, 7d or 30d")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if (*node == "") == (fs.NArg() != 1) || fs.NArg() > 1 {
		return errors.New("usage: slip metrics [--project P] [--environment E] [--range 1h|6h|24h|7d|30d] <name>\n       slip metrics --node ID [--range ...]")
	}
	var path, what string
	if *node != "" {
		path, what = "/api/v1/nodes/"+url.PathEscape(*node)+"/metrics", "server "+*node
	} else {
		ref := scope.ref(fs.Arg(0))
		path, what = ref.path("/metrics"), ref.String()
	}
	var m struct {
		Range  string        `json:"range"`
		Points []metricPoint `json:"points"`
	}
	if err := c.do(http.MethodGet, withQuery(path, url.Values{"range": {*rng}}), nil, &m); err != nil {
		return err
	}
	if len(m.Points) == 0 {
		fmt.Fprintf(stdout, "No metrics for %s in the last %s. Its server sends them once a minute.\n", what, m.Range)
		return nil
	}
	last := m.Points[len(m.Points)-1]
	cpu := make([]float64, len(m.Points))
	mem := make([]float64, len(m.Points))
	var peakCPU float64
	var peakMem int64
	for i, p := range m.Points {
		cpu[i], mem[i] = p.CPU, float64(p.MemoryUsed)
		peakCPU = max(peakCPU, p.CPU)
		peakMem = max(peakMem, p.MemoryUsed)
	}
	fmt.Fprintf(stdout, "%s, last %s (newest point %s)\n\n", what, m.Range, last.At.Local().Format("15:04"))
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "\tNOW\tPEAK\t\n")
	fmt.Fprintf(tw, "CPU\t%.1f%%\t%.1f%%\t%s\n", last.CPU, peakCPU, sparkline(cpu, 40))
	memNow := humanSize(last.MemoryUsed)
	if last.MemoryTotal > 0 {
		memNow += " of " + humanSize(last.MemoryTotal)
	}
	fmt.Fprintf(tw, "Memory\t%s\t%s\t%s\n", memNow, humanSize(peakMem), sparkline(mem, 40))
	if last.DiskTotal > 0 {
		fmt.Fprintf(tw, "Disk\t%s of %s\t\t%.0f%% full\n", humanSize(last.DiskUsed), humanSize(last.DiskTotal), 100*float64(last.DiskUsed)/float64(last.DiskTotal))
	}
	fmt.Fprintf(tw, "Network\t%s/s in, %s/s out\t\t\n", humanSize(last.NetRx), humanSize(last.NetTx))
	if *node == "" {
		fmt.Fprintf(tw, "Restarts\t%d\t\t\n", last.Restarts)
	}
	if err := tw.Flush(); err != nil || *node != "" {
		return err
	}
	if err := printTraffic(c, scope.ref(fs.Arg(0)), *rng, stdout); err != nil {
		return err
	}
	// An older slipd suggests nothing.
	var u struct {
		Advice string `json:"advice"`
	}
	if err := c.do(http.MethodGet, scope.ref(fs.Arg(0)).path("/usage"), nil, &u); err == nil && u.Advice != "" {
		fmt.Fprintf(stdout, "\n%s\n", u.Advice)
	}
	return nil
}

// printTraffic adds a service's requests, if it got any. An older slipd has
// none to tell.
func printTraffic(c *client, ref svcRef, rng string, stdout io.Writer) error {
	type requests struct {
		Requests     int64   `json:"requests"`
		ClientErrors int64   `json:"client_errors"`
		ServerErrors int64   `json:"server_errors"`
		Bytes        int64   `json:"bytes"`
		P50          float64 `json:"p50_ms"`
		P95          float64 `json:"p95_ms"`
	}
	var t struct {
		Total  requests   `json:"total"`
		Points []requests `json:"points"`
	}
	if err := c.do(http.MethodGet, withQuery(ref.path("/traffic"), url.Values{"range": {rng}}), nil, &t); err != nil || t.Total.Requests == 0 {
		return nil
	}
	all, failed := make([]float64, len(t.Points)), make([]float64, len(t.Points))
	for i, p := range t.Points {
		all[i], failed[i] = float64(p.Requests), float64(p.ServerErrors)
	}
	share := func(n int64) string { return fmt.Sprintf("%d (%.1f%%)", n, 100*float64(n)/float64(t.Total.Requests)) }
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "\nRequests\t%d\t%s\n", t.Total.Requests, sparkline(all, 40))
	fmt.Fprintf(tw, "Server errors\t%s\t%s\n", share(t.Total.ServerErrors), sparkline(failed, 40))
	fmt.Fprintf(tw, "Client errors\t%s\t\n", share(t.Total.ClientErrors))
	fmt.Fprintf(tw, "Response time\t%s\thalf within; 95%% within %s\n", millis(t.Total.P50), millis(t.Total.P95))
	fmt.Fprintf(tw, "Sent\t%s\t\n", humanSize(t.Total.Bytes))
	return tw.Flush()
}

// millis writes a response time: 0.4 ms, 230 ms or 1.2 s.
func millis(ms float64) string {
	if ms >= 1000 {
		return fmt.Sprintf("%.1f s", ms/1000)
	}
	return fmt.Sprintf("%g ms", ms)
}

// sparkline draws values as a row of at most width bars, scaled to their
// largest.
func sparkline(values []float64, width int) string {
	if len(values) == 0 {
		return ""
	}
	bars := []rune("▁▂▃▄▅▆▇█")
	// Average down to width buckets.
	n := min(width, len(values))
	buckets := make([]float64, n)
	for i := range n {
		lo, hi := i*len(values)/n, (i+1)*len(values)/n
		var sum float64
		for _, v := range values[lo:hi] {
			sum += v
		}
		buckets[i] = sum / float64(hi-lo)
	}
	top := 0.0
	for _, v := range buckets {
		top = max(top, v)
	}
	var b strings.Builder
	for _, v := range buckets {
		i := 0
		if top > 0 {
			i = min(int(v/top*float64(len(bars)-1)+0.5), len(bars)-1)
		}
		b.WriteRune(bars[i])
	}
	return b.String()
}

const alertsUsage = `usage:
  slip alerts                                   Firing alerts, then recent resolved ones
  slip alerts rules [--project P]               The built-in rules, their thresholds and where each comes from
  slip alerts rule <id> on|off [--project P]    Switch a rule on or off, for everyone or one project
  slip alerts rule <id> [--threshold N] [--for D] [--project P]
                                                Tune a rule; --threshold default or --for default inherits again
  slip alerts rule <id> reset [--project P]     Forget what was changed
  slip alerts channels                          Where alerts are sent, and which rules each gets
  slip alerts channel add --discord URL [--name N] [--rules R,R]
  slip alerts channel add --slack URL [--name N] [--rules R,R]
  slip alerts channel add --teams URL | --google-chat URL | --mattermost URL [--name N] [--rules R,R]
                                                --mattermost is for Rocket.Chat too
  slip alerts channel add --email ADDR,ADDR [--name N] [--rules R,R]
  slip alerts channel add --telegram CHAT_ID [--name N] [--rules R,R]
                                                The bot's token is read from standard input
  slip alerts channel add --ntfy URL [--with-token] [--name N] [--rules R,R]
  slip alerts channel add --gotify URL | --pushover USER_KEY | --pagerduty us|eu [--name N] [--rules R,R]
                                                The token, or PagerDuty's integration key, is read from standard input
  slip alerts channel add --webhook URL [--name N] [--rules R,R]
  slip alerts channel rules <id> all|R,R        Choose which rules a channel gets
  slip alerts channel test <id>                 Send a test message
  slip alerts channel rm <id>
  slip alerts smtp                              The SMTP server alert emails go through
  slip alerts smtp set --host H --from ADDR [--port P] [--security starttls|tls|none] [--user U [--keep-password]]
                                                Set it; with --user, the password is read from standard input
  slip alerts smtp test <address>               Send a test email
  slip alerts smtp rm                           Forget it`

// alertsCommand shows alerts and sets where they go: slip alerts.
func alertsCommand(c *client, args []string, stdout, stderr io.Writer) error {
	switch {
	case len(args) == 0:
		return listAlerts(c, stdout)
	case args[0] == "rules":
		return alertRulesCommand(c, args[1:], stdout, stderr)
	case args[0] == "rule":
		return alertRuleCommand(c, args[1:], stdout, stderr)
	case args[0] == "channels" && len(args) == 1:
		var out struct {
			Channels []struct {
				ID         string     `json:"id"`
				Kind       string     `json:"kind"`
				Name       string     `json:"name"`
				URL        string     `json:"url"`
				Recipients []string   `json:"recipients"`
				ChatID     string     `json:"chat_id"`
				Rules      []string   `json:"rules"`
				LastSentAt *time.Time `json:"last_sent_at"`
				LastError  string     `json:"last_error"`
			} `json:"channels"`
		}
		if err := c.do(http.MethodGet, "/api/v1/alert-channels", nil, &out); err != nil {
			return err
		}
		if len(out.Channels) == 0 {
			fmt.Fprintln(stdout, "No alert channels. Add one with: slip alerts channel add --discord URL")
			return nil
		}
		tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tKIND\tNAME\tSENDS TO\tRULES\tLAST SENT")
		for _, ch := range out.Channels {
			last := "never"
			if ch.LastSentAt != nil {
				last = ch.LastSentAt.Local().Format("2006-01-02 15:04")
				if ch.LastError != "" {
					last += " (failed: " + ch.LastError + ")"
				}
			}
			to, rules := ch.URL, "all"
			if len(ch.Recipients) > 0 {
				to = strings.Join(ch.Recipients, ", ")
			}
			if ch.ChatID != "" {
				to = "chat " + ch.ChatID
			}
			if ch.Kind == "pushover" {
				to = "Pushover"
			}
			if ch.Rules != nil {
				rules = strings.Join(ch.Rules, ",")
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", ch.ID, ch.Kind, ch.Name, to, rules, last)
		}
		return tw.Flush()
	case args[0] == "channel" && len(args) >= 2 && args[1] == "add":
		fs := flag.NewFlagSet("alerts channel add", flag.ContinueOnError)
		fs.SetOutput(stderr)
		discord := fs.String("discord", "", "a Discord channel's webhook URL")
		slack := fs.String("slack", "", "a Slack incoming webhook URL")
		email := fs.String("email", "", "comma-separated email addresses")
		webhook := fs.String("webhook", "", "a URL to POST signed JSON to")
		telegram := fs.String("telegram", "", "the ID of the chat a Telegram bot writes to; its token is read from standard input")
		teams := fs.String("teams", "", "the URL of a Teams workflow that posts to a channel")
		googleChat := fs.String("google-chat", "", "a Google Chat space's webhook URL")
		mattermost := fs.String("mattermost", "", "a Mattermost or Rocket.Chat incoming webhook URL")
		ntfy := fs.String("ntfy", "", "an ntfy topic's address, such as https://ntfy.sh/my-topic")
		withToken := fs.Bool("with-token", false, "with --ntfy, read an access token from standard input")
		gotify := fs.String("gotify", "", "a Gotify server's address; its application's token is read from standard input")
		pushover := fs.String("pushover", "", "a Pushover user or group key; the API token is read from standard input")
		pagerduty := fs.String("pagerduty", "", "us or eu, where the PagerDuty account is; the integration key is read from standard input")
		name := fs.String("name", "", "a name for the channel")
		rules := fs.String("rules", "", "comma-separated rules the channel gets; every rule when not given")
		if err := fs.Parse(args[2:]); err != nil {
			return err
		}
		req := map[string]any{"name": *name}
		given := 0
		for kind, v := range map[string]string{"discord": *discord, "slack": *slack, "webhook": *webhook, "email": *email, "telegram": *telegram,
			"teams": *teams, "googlechat": *googleChat, "mattermost": *mattermost, "ntfy": *ntfy, "gotify": *gotify, "pushover": *pushover, "pagerduty": *pagerduty} {
			if v == "" {
				continue
			}
			given++
			req["kind"] = kind
			switch kind {
			case "email":
				req["recipients"] = splitList(v)
			case "telegram":
				req["chat_id"] = v
			case "pushover":
				req["user_key"] = v
			case "pagerduty":
				switch v {
				case "us":
				case "eu":
					req["url"] = "https://events.eu.pagerduty.com"
				default:
					return errors.New("--pagerduty is us or eu, where the account is")
				}
			default:
				req["url"] = v
			}
		}
		if given != 1 || fs.NArg() != 0 || (*withToken && *ntfy == "") {
			return errors.New(alertsUsage)
		}
		if *rules != "" {
			req["rules"] = splitList(*rules)
		}
		if *telegram != "" || *withToken || *gotify != "" || *pushover != "" || *pagerduty != "" {
			// Not a flag, so that the token stays out of the shell's history.
			raw, err := io.ReadAll(io.LimitReader(stdin, 4<<10))
			if err != nil {
				return err
			}
			token := strings.TrimSpace(string(raw))
			if token == "" {
				if *telegram == "" {
					return errors.New("give the token or key on standard input, such as: echo $TOKEN | slip alerts channel add ...")
				}
				return errors.New("give the bot's token on standard input, such as: echo $TELEGRAM_BOT_TOKEN | slip alerts channel add --telegram CHAT_ID")
			}
			if *telegram != "" {
				req["bot_token"] = token
			} else {
				req["token"] = token
			}
		}
		var out struct {
			ID     string `json:"id"`
			Secret string `json:"secret"`
		}
		if err := c.do(http.MethodPost, "/api/v1/alert-channels", req, &out); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Alert channel %s added. Send a test with: slip alerts channel test %s\n", out.ID, out.ID)
		if out.Secret != "" {
			fmt.Fprintf(stdout, "\nIts signing secret, shown only now:\n  %s\nEach request carries X-Slipway-Timestamp and X-Slipway-Signature: v1=<hex HMAC-SHA256 of \"<timestamp>.<body>\">.\n", out.Secret)
		}
		return nil
	case args[0] == "channel" && len(args) == 4 && args[1] == "rules":
		var rules []string // null: every rule
		if args[3] != "all" {
			rules = splitList(args[3])
		}
		if err := c.do(http.MethodPut, "/api/v1/alert-channels/"+url.PathEscape(args[2])+"/rules", map[string]any{"rules": rules}, nil); err != nil {
			return err
		}
		if rules == nil {
			fmt.Fprintf(stdout, "Alert channel %s gets every rule.\n", args[2])
		} else {
			fmt.Fprintf(stdout, "Alert channel %s gets %s.\n", args[2], strings.Join(rules, ", "))
		}
		return nil
	case args[0] == "smtp":
		return smtpCommand(c, args[1:], stdout, stderr)
	case args[0] == "channel" && len(args) == 3 && args[1] == "test":
		if err := c.do(http.MethodPost, "/api/v1/alert-channels/"+url.PathEscape(args[2])+"/test", nil, nil); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "The test message was delivered.")
		return nil
	case args[0] == "channel" && len(args) == 3 && args[1] == "rm":
		if err := c.do(http.MethodDelete, "/api/v1/alert-channels/"+url.PathEscape(args[2]), nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Alert channel %s removed.\n", args[2])
		return nil
	}
	return errors.New(alertsUsage)
}

func listAlerts(c *client, stdout io.Writer) error {
	var out struct {
		Alerts []struct {
			Rule       string     `json:"rule"`
			Subject    string     `json:"subject"`
			Message    string     `json:"message"`
			Firing     bool       `json:"firing"`
			StartedAt  time.Time  `json:"started_at"`
			ResolvedAt *time.Time `json:"resolved_at"`
		} `json:"alerts"`
	}
	if err := c.do(http.MethodGet, "/api/v1/alerts", nil, &out); err != nil {
		return err
	}
	if len(out.Alerts) == 0 {
		fmt.Fprintln(stdout, "No alerts.")
		return nil
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "STATE\tRULE\tSUBJECT\tSINCE\tMESSAGE")
	for i, a := range out.Alerts {
		if i == 50 {
			break
		}
		st, since := "FIRING", a.StartedAt.Local().Format("2006-01-02 15:04")
		if !a.Firing {
			st = "resolved"
			if a.ResolvedAt != nil {
				since += " to " + a.ResolvedAt.Local().Format("15:04")
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", st, a.Rule, a.Subject, since, a.Message)
	}
	return tw.Flush()
}

// splitList splits a comma-separated flag value, dropping empty items.
func splitList(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// smtpCommand shows and sets the SMTP server: slip alerts smtp.
func smtpCommand(c *client, args []string, stdout, stderr io.Writer) error {
	switch {
	case len(args) == 0:
		var v struct {
			Configured  bool   `json:"configured"`
			Host        string `json:"host"`
			Port        int    `json:"port"`
			Security    string `json:"security"`
			Username    string `json:"username"`
			From        string `json:"from"`
			PasswordSet bool   `json:"password_set"`
		}
		if err := c.do(http.MethodGet, "/api/v1/smtp", nil, &v); err != nil {
			return err
		}
		if !v.Configured {
			fmt.Fprintln(stdout, "No SMTP server is set. Set one with: slip alerts smtp set --host smtp.example.com --from alerts@example.com --user USER < password.txt")
			return nil
		}
		user := "(none)"
		if v.Username != "" {
			user = v.Username
			if v.PasswordSet {
				user += " (password set)"
			}
		}
		fmt.Fprintf(stdout, "Server:   %s:%d (%s)\nSign in:  %s\nFrom:     %s\n", v.Host, v.Port, v.Security, user, v.From)
		return nil
	case args[0] == "set":
		fs := flag.NewFlagSet("alerts smtp set", flag.ContinueOnError)
		fs.SetOutput(stderr)
		host := fs.String("host", "", "the SMTP server's host name")
		port := fs.Int("port", 0, "its port; 587 for starttls, 465 for tls, 25 for none when not given")
		security := fs.String("security", "starttls", "starttls, tls (implicit, port 465) or none (a relay on this network)")
		user := fs.String("user", "", "the user name to sign in with; the password is read from standard input")
		keep := fs.Bool("keep-password", false, "keep the password already set for this user instead of reading one")
		from := fs.String("from", "", "the address alerts come from, such as \"Slipway <alerts@example.com>\"")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *host == "" || *from == "" || fs.NArg() != 0 {
			return errors.New("give --host and --from; see slip alerts")
		}
		req := map[string]any{"host": *host, "port": *port, "security": *security, "username": *user, "from": *from}
		if *user != "" && !*keep {
			raw, err := io.ReadAll(io.LimitReader(stdin, 4<<10))
			if err != nil {
				return err
			}
			pw := strings.TrimRight(string(raw), "\r\n")
			if pw == "" {
				return errors.New("give the password on standard input, such as: echo $SMTP_PASSWORD | slip alerts smtp set ... (or --keep-password)")
			}
			req["password"] = pw
		}
		fmt.Fprintf(stderr, "Checking that slipd can sign in to %s...\n", *host)
		if err := c.do(http.MethodPut, "/api/v1/smtp", req, nil); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "SMTP server set. Send a test with: slip alerts smtp test you@example.com")
		return nil
	case args[0] == "test" && len(args) == 2:
		if err := c.do(http.MethodPost, "/api/v1/smtp/test", map[string]string{"to": args[1]}, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "A test email went to %s.\n", args[1])
		return nil
	case args[0] == "rm" && len(args) == 1:
		if err := c.do(http.MethodDelete, "/api/v1/smtp", nil, nil); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "SMTP server forgotten. Email channels fail until one is set again.")
		return nil
	}
	return errors.New(alertsUsage)
}
